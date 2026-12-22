package admin_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// fakeOutboundPolicies records what update-instance writes (#4511).
type fakeOutboundPolicies struct {
	hosts    []string
	expected []repository.InstanceOutboundPolicy
	policies []repository.InstanceOutboundPolicy
	ok       bool
	err      error
	// conflicts makes the next calls report a changed policy, after running
	// onConflict (which can change the stored row as another writer would).
	conflicts  int
	onConflict func()
}

func (f *fakeOutboundPolicies) SetOutboundPolicyIf(host string, expected, p repository.InstanceOutboundPolicy) (bool, error) {
	if f.conflicts > 0 {
		f.conflicts--
		if f.onConflict != nil {
			f.onConflict()
		}
		return false, nil
	}
	f.hosts = append(f.hosts, host)
	f.expected = append(f.expected, expected)
	f.policies = append(f.policies, p)
	return f.ok, f.err
}

var (
	outboundAdmin     = &model.User{ID: "outadm"}
	outboundModerator = &model.User{ID: "outmod"}
)

// setupOutboundPolicy returns a handler with a remote instance, an
// administrator (outboundAdmin), a moderator who is not an administrator
// (outboundModerator), the policy writer and the moderation log.
func setupOutboundPolicy(t *testing.T, inst *model.Instance) (*apiadmin.Handler, *fakeOutboundPolicies, *testutil.MockModerationLogRepository, *testutil.MockInstanceRepository) {
	t.Helper()
	h, _, _, roleRepo, assignRepo := newTestHandlerWithAssign(t)
	roleRepo.Roles["outadmrole"] = &model.Role{ID: "outadmrole", IsAdministrator: true}
	roleRepo.Roles["outmodrole"] = &model.Role{ID: "outmodrole", IsModerator: true}
	assignRepo.Assignments["outadm:outadmrole"] = &model.RoleAssignment{ID: "oa1", UserID: "outadm", RoleID: "outadmrole"}
	assignRepo.Assignments["outmod:outmodrole"] = &model.RoleAssignment{ID: "oa2", UserID: "outmod", RoleID: "outmodrole"}
	instRepo := testutil.NewMockInstanceRepository()
	if inst != nil {
		require.NoError(t, instRepo.Create(inst))
	}
	h.SetInstanceRepo(instRepo)
	pol := &fakeOutboundPolicies{ok: true}
	h.SetInstanceOutboundPolicies(pol)
	return h, pol, attachModLog(t, h), instRepo
}

func TestFederationUpdateInstance_OutboundPolicy_AdminWritesAndLogs(t *testing.T) {
	h, pol, logs, _ := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example"})
	rec := doPost(h.FederationUpdateInstance, `{"host":"Remote.Example","outboundRoute":"direct","outboundAddressFamily":"ipv6"}`, outboundAdmin)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	// 正規化した後の、instance の行の host で書く (SetOutboundPolicy は完全一致)
	assert.Equal(t, []string{"remote.example"}, pol.hosts)
	assert.Equal(t, []repository.InstanceOutboundPolicy{{Route: "direct", Family: "ipv6"}}, pol.policies)
	// 読んだ値と一致するときだけ書く (未設定の列は default)
	assert.Equal(t, []repository.InstanceOutboundPolicy{{Route: "default", Family: "default"}}, pol.expected)

	require.Eventually(t, func() bool { return len(logs.Snapshot()) == 1 }, time.Second, 5*time.Millisecond)
	l := logs.Snapshot()[0]
	assert.Equal(t, "updateRemoteInstanceOutboundPolicy", l.Type)
	assert.Equal(t, "outadm", l.UserID)
	var info map[string]any
	require.NoError(t, json.Unmarshal(l.Info, &info))
	assert.Equal(t, map[string]any{
		"id": "i1", "host": "remote.example",
		"before": map[string]any{"route": "default", "family": "default"},
		"after":  map[string]any{"route": "direct", "family": "ipv6"},
	}, info)
}

// 片方だけ送ったら、もう片方は今の値のまま書く。
func TestFederationUpdateInstance_OutboundPolicy_KeepsTheOtherField(t *testing.T) {
	h, pol, _, _ := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", OutboundRoute: "proxy", OutboundAddressFamily: "ipv4"})
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundAddressFamily":"prefer-ipv6"}`, outboundAdmin)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, []repository.InstanceOutboundPolicy{{Route: "proxy", Family: "prefer-ipv6"}}, pol.policies)

	rec = doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"relay"}`, outboundAdmin)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, repository.InstanceOutboundPolicy{Route: "relay", Family: "ipv4"}, pol.policies[1])
}

// 今と同じ値なら書かず、ログも残さない。
func TestFederationUpdateInstance_OutboundPolicy_UnchangedWritesNothing(t *testing.T) {
	h, pol, logs, _ := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", OutboundRoute: "direct"})
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct","outboundAddressFamily":"default"}`, outboundAdmin)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Empty(t, pol.hosts)
	assertNoLogWritten(t, logs)
}

// モデレーター (管理者でない) は経路と IPv4/IPv6 を変えられない。ほかの項目と
// 一緒に送っても、何も書かない。
func TestFederationUpdateInstance_OutboundPolicy_ModeratorDenied(t *testing.T) {
	for _, body := range []string{
		`{"host":"remote.example","outboundRoute":"direct"}`,
		`{"host":"remote.example","outboundAddressFamily":"ipv4"}`,
		`{"host":"remote.example","isSuspended":true,"outboundRoute":"direct"}`,
	} {
		t.Run(body, func(t *testing.T) {
			h, pol, logs, instRepo := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", SuspensionState: model.SuspensionStateNone})
			rec := doPost(h.FederationUpdateInstance, body, outboundModerator)
			assert.Equal(t, http.StatusForbidden, rec.Code)
			assert.Contains(t, rec.Body.String(), "ROLE_PERMISSION_DENIED")
			assert.Empty(t, pol.hosts)
			assert.Equal(t, model.SuspensionStateNone, instRepo.Instances["remote.example"].SuspensionState)
			assertNoLogWritten(t, logs)
		})
	}
}

// 実行者が分からないときと、ロールを判定できないときも断る。
func TestFederationUpdateInstance_OutboundPolicy_DeniedWithoutAnAdministrator(t *testing.T) {
	h, pol, _, _ := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example"})
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct"}`, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, pol.hosts)

	h, _, _, _ = newTestHandlerNoRoles(t)
	instRepo := testutil.NewMockInstanceRepository()
	require.NoError(t, instRepo.Create(&model.Instance{ID: "i1", Host: "remote.example"}))
	h.SetInstanceRepo(instRepo)
	pol = &fakeOutboundPolicies{ok: true}
	h.SetInstanceOutboundPolicies(pol)
	rec = doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct"}`, outboundAdmin)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, pol.hosts)
}

// 経路を送らないモデレーターの操作は、これまでどおり通る。
func TestFederationUpdateInstance_OutboundPolicy_ModeratorKeepsUpstreamFields(t *testing.T) {
	h, pol, _, instRepo := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", SuspensionState: model.SuspensionStateNone})
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","isSuspended":true}`, outboundModerator)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, model.SuspensionStateManuallySuspended, instRepo.Instances["remote.example"].SuspensionState)
	assert.Empty(t, pol.hosts)
}

func TestFederationUpdateInstance_OutboundPolicy_InvalidValues(t *testing.T) {
	for _, body := range []string{
		`{"host":"remote.example","outboundRoute":"tor"}`,
		`{"host":"remote.example","outboundRoute":""}`,
		`{"host":"remote.example","outboundAddressFamily":"ipv5"}`,
		`{"host":"remote.example","outboundAddressFamily":"IPV4"}`,
		`{"host":"remote.example","isSuspended":true,"outboundRoute":"direct","outboundAddressFamily":"x"}`,
	} {
		t.Run(body, func(t *testing.T) {
			h, pol, logs, instRepo := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", SuspensionState: model.SuspensionStateNone})
			rec := doPost(h.FederationUpdateInstance, body, outboundAdmin)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Empty(t, pol.hosts)
			assert.Equal(t, model.SuspensionStateNone, instRepo.Instances["remote.example"].SuspensionState)
			assertNoLogWritten(t, logs)
		})
	}
}

// 読んだ後に別の管理者が変えていたら、読み直して送られた項目だけを重ね直す。
// もう片方は読み直した値を保ち、ログの before も読み直した値になる。
func TestFederationUpdateInstance_OutboundPolicy_RereadsOnAConcurrentChange(t *testing.T) {
	h, pol, logs, instRepo := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", OutboundRoute: "default", OutboundAddressFamily: "default"})
	pol.conflicts = 1
	pol.onConflict = func() { instRepo.Instances["remote.example"].OutboundAddressFamily = "ipv4" }
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct"}`, outboundAdmin)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, []repository.InstanceOutboundPolicy{{Route: "default", Family: "ipv4"}}, pol.expected)
	assert.Equal(t, []repository.InstanceOutboundPolicy{{Route: "direct", Family: "ipv4"}}, pol.policies)

	require.Eventually(t, func() bool { return len(logs.Snapshot()) == 1 }, time.Second, 5*time.Millisecond)
	var info map[string]any
	require.NoError(t, json.Unmarshal(logs.Snapshot()[0].Info, &info))
	assert.Equal(t, map[string]any{"route": "default", "family": "ipv4"}, info["before"])
	assert.Equal(t, map[string]any{"route": "direct", "family": "ipv4"}, info["after"])
}

// 読み直しても変わり続けるなら、書かずに 500。読み直したら行が消えていたら 404。
func TestFederationUpdateInstance_OutboundPolicy_GivesUpOrNotFoundAfterRereads(t *testing.T) {
	h, pol, logs, _ := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example"})
	pol.conflicts = 3
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct"}`, outboundAdmin)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Empty(t, pol.hosts)
	assertNoLogWritten(t, logs)

	h, pol, logs, instRepo := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example"})
	pol.conflicts = 1
	pol.onConflict = func() { delete(instRepo.Instances, "remote.example") }
	rec = doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct"}`, outboundAdmin)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assertNoLogWritten(t, logs)
}

// 書けなかったら 500 を返し、本家の項目も書かず、ログも残さない。
func TestFederationUpdateInstance_OutboundPolicy_WriteFailure(t *testing.T) {
	h, pol, logs, instRepo := setupOutboundPolicy(t, &model.Instance{ID: "i1", Host: "remote.example", SuspensionState: model.SuspensionStateNone})
	pol.err = errors.New("db down")
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","isSuspended":true,"outboundRoute":"direct"}`, outboundAdmin)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, model.SuspensionStateNone, instRepo.Instances["remote.example"].SuspensionState)
	assertNoLogWritten(t, logs)
}

// 書き込みの口が無い構成では、黙って捨てずに 500 を返す。
func TestFederationUpdateInstance_OutboundPolicy_NotWired(t *testing.T) {
	h, _, _, roleRepo, assignRepo := newTestHandlerWithAssign(t)
	roleRepo.Roles["outadmrole"] = &model.Role{ID: "outadmrole", IsAdministrator: true}
	assignRepo.Assignments["outadm:outadmrole"] = &model.RoleAssignment{ID: "oa1", UserID: "outadm", RoleID: "outadmrole"}
	instRepo := testutil.NewMockInstanceRepository()
	require.NoError(t, instRepo.Create(&model.Instance{ID: "i1", Host: "remote.example"}))
	h.SetInstanceRepo(instRepo)
	rec := doPost(h.FederationUpdateInstance, `{"host":"remote.example","outboundRoute":"direct"}`, outboundAdmin)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}
