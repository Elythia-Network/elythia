package admin_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/core/iplookuplog"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/core/signup"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

func withModLog(t *testing.T, h *apiadmin.Handler) *testutil.MockModerationLogRepository {
	t.Helper()
	logs := testutil.NewMockModerationLogRepository()
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	h.SetModLogService(moderationlog.New(logs, gen, nil))
	return logs
}

func waitModLogs(t *testing.T, logs *testutil.MockModerationLogRepository, n int) []*model.ModerationLog {
	t.Helper()
	var rows []*model.ModerationLog
	require.Eventually(t, func() bool {
		var err error
		rows, err = logs.List(model.ModerationLogFilter{Limit: 10})
		return err == nil && len(rows) == n
	}, 2*time.Second, 5*time.Millisecond)
	return rows
}

// ジョブ 1 件の操作も、一括の操作と同じく、これから動く予約投稿とアカウント削除を
// 守る。終わった記録と、ほかの種類のジョブは触れる。
func TestQueueSingleJob_ProtectsPendingUserJobs(t *testing.T) {
	for _, tt := range []struct {
		name, taskType, state string
		refused               bool
	}{
		{"pending scheduled note", queue.TaskTypePostScheduledNote, "wait", true},
		{"running account deletion", queue.TaskTypeDeleteAccount, "active", true},
		{"failed account deletion", queue.TaskTypeDeleteAccount, "failed", false},
		{"completed scheduled note", queue.TaskTypePostScheduledNote, "completed", false},
		{"pending delivery", "ap:deliver", "wait", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, _, _, _ := newTestHandler(t)
			logs := withModLog(t, h)
			insp := &stubQueueInspector{task: map[string]*apiadmin.QueueTaskSummary{
				"j1": {ID: "j1", Queue: "deliver", Type: tt.taskType, State: tt.state},
			}}
			h.SetQueueInspector(insp)
			const body = `{"queue":"deliver","jobId":"j1"}`
			retry := doPost(h.QueueRetryJob, body, adminUser)
			remove := doPost(h.QueueRemoveJob, body, adminUser)
			if tt.refused {
				assert.Equal(t, http.StatusBadRequest, retry.Code)
				assert.Contains(t, retry.Body.String(), "PROTECTED_JOB")
				assert.Equal(t, http.StatusBadRequest, remove.Code)
				assert.Empty(t, insp.runCalls)
				assert.Empty(t, insp.deleted)
				rows, err := logs.List(model.ModerationLogFilter{Limit: 10})
				require.NoError(t, err)
				assert.Empty(t, rows)
				return
			}
			assert.Equal(t, http.StatusNoContent, retry.Code)
			assert.Equal(t, http.StatusNoContent, remove.Code)
			assert.Equal(t, []string{"j1"}, insp.runCalls)
			assert.Equal(t, []string{"j1"}, insp.deleted)
			var types []string
			for _, l := range waitModLogs(t, logs, 2) {
				types = append(types, l.Type)
				assert.JSONEq(t, `{"queue":"deliver","jobId":"j1","type":"`+tt.taskType+`"}`, string(l.Info))
			}
			assert.ElementsMatch(t, []string{"retryQueueJob", "removeQueueJob"}, types)
		})
	}
}

func TestUpdateOutboundRelay_LeavesModerationLog(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	metaRepo.Meta.WorkersRelayDisabled = false
	logs := withModLog(t, h)
	require.Equal(t, http.StatusNoContent, doPost(h.UpdateOutboundRelay, `{"disabled":true}`, adminUser).Code)
	rows := waitModLogs(t, logs, 1)
	assert.Equal(t, "updateServerSettings", rows[0].Type)
	assert.JSONEq(t, `{"before":{"workersRelayDisabled":false},"after":{"workersRelayDisabled":true}}`, string(rows[0].Info))
}

// 対象として断る相手は、候補にも出さない。管理者には出す。
func TestIPLookups_HidePrivilegedAccountsFromModerators(t *testing.T) {
	now := time.Now()
	setup := func(t *testing.T) *apiadmin.Handler {
		h, users, _, roles, assigns := newTestHandlerWithAssign(t)
		roles.Roles["mod"] = &model.Role{ID: "mod", IsModerator: true}
		roles.Roles["admin"] = &model.Role{ID: "admin", IsAdministrator: true}
		roles.Roles["mod"].Policies = datatypes.JSON(`{"canSearchIpHistory":{"useDefault":false,"priority":0,"value":true}}`)
		for user, roleID := range map[string]string{"me-mod": "mod", "me-admin": "admin", "other-mod": "mod", "other-admin": "admin"} {
			assigns.Assignments[user+":"+roleID] = &model.RoleAssignment{ID: "a-" + user, UserID: user, RoleID: roleID}
		}
		for _, u := range []string{"target", "plain", "other-mod", "other-admin"} {
			users.Users[u] = &model.User{ID: u, Username: strings.ReplaceAll(u, "-", "_")}
		}
		users.Users["the-root"] = &model.User{ID: "the-root", Username: "root", IsRoot: true}
		users.Users["system"] = &model.User{ID: "system", Username: "instance.actor"}
		stub := &stubIPRelated{
			stubIPSearch: stubIPSearch{hasAny: true, rows: []repository.UserIPAccountRow{
				ipRow("plain", now, now, 1), ipRow("other-mod", now, now, 1), ipRow("other-admin", now, now, 1),
				ipRow("the-root", now, now, 1), ipRow("system", now, now, 1),
			}},
			ipRows: []repository.UserIPWindowRow{winRow("192.0.2.1", now)},
			sharedRows: []repository.UserIPSharedRow{
				sharedRow("plain", "192.0.2.1", now), sharedRow("other-mod", "192.0.2.1", now), sharedRow("other-admin", "192.0.2.1", now),
				sharedRow("the-root", "192.0.2.1", now), sharedRow("system", "192.0.2.1", now),
			},
		}
		h.SetIPSearchRepo(stub)
		return h
	}
	type result struct {
		DroppedCount int `json:"droppedCount"`
		Accounts     []struct {
			User struct{ ID string } `json:"user"`
		} `json:"accounts"`
		Candidates []struct {
			User struct{ ID string } `json:"user"`
		} `json:"candidates"`
	}
	for _, tt := range []struct {
		actor   string
		want    []string
		dropped int
	}{
		{"me-mod", []string{"plain"}, 4},
		{"me-admin", []string{"plain", "other-mod", "other-admin", "the-root", "system"}, 0},
	} {
		t.Run(tt.actor, func(t *testing.T) {
			h := setup(t)
			me := &model.User{ID: tt.actor}
			for body, call := range map[string]func() *result{
				"accounts": func() *result {
					rec := doPost(h.IPAccounts, `{"ip":"192.0.2.1"}`, me)
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					var r result
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
					return &r
				},
				"related": func() *result {
					rec := doPost(h.IPRelatedAccounts, `{"userId":"target"}`, me)
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					var r result
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
					return &r
				},
			} {
				r := call()
				var got []string
				for _, a := range append(r.Accounts, r.Candidates...) {
					got = append(got, a.User.ID)
				}
				assert.ElementsMatch(t, tt.want, got, body)
				assert.Equal(t, tt.dropped, r.DroppedCount, body)
			}
		})
	}

	for _, failFor := range []string{"me-mod", "plain"} {
		t.Run("undetermined privileges of "+failFor+" fail closed", func(t *testing.T) {
			users, meta, roles := testutil.NewMockUserRepository(), testutil.NewMockMetaRepository(), testutil.NewMockRoleRepository()
			meta.Meta = &model.Meta{ID: "x"}
			users.Users["plain"] = &model.User{ID: "plain"}
			gen, err := id.NewGenerator("aidx")
			require.NoError(t, err)
			roleSvc := role.NewService(roles, &failingForUserRepo{MockRoleAssignmentRepository: testutil.NewMockRoleAssignmentRepository(roles), userID: failFor}, meta, gen)
			h := apiadmin.NewHandler(signup.NewService(users, meta, gen, nil, nil, nil), roleSvc, meta, users, gen, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			h.SetIPSearchRepo(&stubIPSearch{hasAny: true, rows: []repository.UserIPAccountRow{ipRow("plain", now, now, 1)}})
			assert.Equal(t, http.StatusInternalServerError, doPost(h.IPAccounts, `{"ip":"192.0.2.1"}`, &model.User{ID: "me-mod"}).Code)
		})
	}
}

// failingForUserRepo makes the role lookup of one user fail.
type failingForUserRepo struct {
	*testutil.MockRoleAssignmentRepository
	userID string
}

func (r *failingForUserRepo) ListByUser(userID string) ([]*model.RoleAssignment, error) {
	if userID == r.userID {
		return nil, assert.AnError
	}
	return r.MockRoleAssignmentRepository.ListByUser(userID)
}

// アップロード元の IP を返したときだけ、照会として記録し、キャッシュさせない。
func TestDriveShowFile_RecordsDisclosedIP(t *testing.T) {
	h, _, _, roles, assigns := newTestHandlerWithAssign(t)
	roles.Roles["admin"] = &model.Role{ID: "admin", IsAdministrator: true}
	assigns.Assignments["me:admin"] = &model.RoleAssignment{ID: "a1", UserID: "me", RoleID: "admin"}
	audit := &stubAuditRepo{}
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	h.SetIPLookupAuditForTest(iplookuplog.NewService(audit, gen))
	files := testutil.NewMockDriveFileRepository()
	owner, ip := "owner", "192.0.2.7"
	require.NoError(t, files.Create(&model.DriveFile{ID: "with-ip", UserID: &owner, Type: "image/png", RequestIP: &ip}))
	require.NoError(t, files.Create(&model.DriveFile{ID: "headers-only", UserID: &owner, Type: "image/png", RequestHeaders: datatypes.JSON(`{"x-real-ip":"192.0.2.7"}`)}))
	require.NoError(t, files.Create(&model.DriveFile{ID: "no-ip", UserID: &owner, Type: "image/png"}))
	h.SetDriveFileRepo(files)

	for _, tt := range []struct {
		file, user string
		recorded   bool
	}{
		{"with-ip", "me", true}, {"headers-only", "me", true}, {"no-ip", "me", false}, {"with-ip", "nobody", false},
	} {
		audit.written = nil
		rec := doPost(h.DriveShowFile, `{"fileId":"`+tt.file+`"}`, &model.User{ID: tt.user})
		require.Equal(t, http.StatusOK, rec.Code)
		if !tt.recorded {
			assert.Empty(t, audit.written, tt.file+"/"+tt.user)
			assert.Empty(t, rec.Header().Get("Cache-Control"))
			continue
		}
		require.Len(t, audit.written, 1, tt.file)
		assert.Equal(t, model.IPLookupKindDriveFile, audit.written[0].Kind)
		assert.Equal(t, "me", audit.written[0].UserID)
		assert.Equal(t, owner, audit.written[0].TargetUserID)
		assert.Contains(t, rec.Header().Get("Cache-Control"), "no-store")
	}
}

// ほかのモデレーター以上の接続元は、ファイルの詳細とログインの記録でも、管理者にだけ
// 見せる。自分のものは見える。
func TestUploaderAndSigninIPs_HidePrivilegedOwnersFromModerators(t *testing.T) {
	const ip = "192.0.2.7"
	for _, tt := range []struct {
		me, owner     string
		file, signins bool
	}{
		{"me-mod", "plain", true, true},
		{"me-mod", "me-mod", true, true},
		{"me-mod", "other-mod", false, false},
		{"me-mod", "other-admin", false, false},
		{"me-mod", "the-root", false, false},
		{"me-mod", "old-root", false, false},
		{"me-mod", "instance.actor", false, false},
		{"me-admin", "instance.actor", true, true},
		{"me-admin", "other-mod", true, true},
		{"me-admin", "the-root", true, true},
	} {
		t.Run(tt.me+" reads "+tt.owner, func(t *testing.T) {
			h, users, meta, roles, assigns := newTestHandlerWithAssign(t)
			root := "the-root"
			meta.Meta.RootUserID = &root
			roles.Roles["mod"] = &model.Role{ID: "mod", IsModerator: true, Policies: datatypes.JSON(`{"canSearchIpHistory":{"useDefault":false,"priority":0,"value":true}}`)}
			roles.Roles["admin"] = &model.Role{ID: "admin", IsAdministrator: true}
			for user, roleID := range map[string]string{"me-mod": "mod", "me-admin": "admin", "other-mod": "mod", "other-admin": "admin"} {
				assigns.Assignments[user+":"+roleID] = &model.RoleAssignment{ID: "a-" + user, UserID: user, RoleID: roleID}
			}
			for _, u := range []string{"plain", "me-mod", "me-admin", "other-mod", "other-admin", "the-root"} {
				users.Users[u] = &model.User{ID: u, Username: strings.ReplaceAll(u, "-", "_")}
			}
			users.Users["old-root"] = &model.User{ID: "old-root", Username: "old_root", IsRoot: true}
			users.Users["instance.actor"] = &model.User{ID: "instance.actor", Username: "instance.actor"}
			signins := testutil.NewMockSigninRepository()
			require.NoError(t, signins.Create(&model.Signin{ID: "s1", UserID: tt.owner, IP: ip, Success: true}))
			h.SetSigninRepo(signins)
			files := testutil.NewMockDriveFileRepository()
			addr := ip
			require.NoError(t, files.Create(&model.DriveFile{ID: "f", UserID: &tt.owner, Type: "image/png", RequestIP: &addr}))
			h.SetDriveFileRepo(files)
			me := &model.User{ID: tt.me}
			assert.Equal(t, tt.file, strings.Contains(doPost(h.DriveShowFile, `{"fileId":"f"}`, me).Body.String(), ip), "show-file")
			rec := doPost(h.ShowUser, `{"userId":"`+tt.owner+`"}`, me)
			assert.Equal(t, tt.signins, strings.Contains(rec.Body.String(), ip), "show-user")
			if rec.Code == http.StatusOK {
				assert.Contains(t, rec.Header().Get("Cache-Control"), "no-store", "伏せた応答にも、ほかの管理情報が載る")
			}
		})
	}
}

// root かどうかを確かめられないときは、アップロード元の IP を伏せる。
func TestDriveShowFile_HidesIPWhenRootIsUndetermined(t *testing.T) {
	users, roles := testutil.NewMockUserRepository(), testutil.NewMockRoleRepository()
	inner := testutil.NewMockMetaRepository()
	inner.Meta = &model.Meta{ID: "x"}
	meta := &failingMetaRepo{MetaRepository: inner}
	assigns := testutil.NewMockRoleAssignmentRepository(roles)
	roles.Roles["mod"] = &model.Role{ID: "mod", IsModerator: true, Policies: datatypes.JSON(`{"canSearchIpHistory":{"useDefault":false,"priority":0,"value":true}}`)}
	assigns.Assignments["me:mod"] = &model.RoleAssignment{ID: "a1", UserID: "me", RoleID: "mod"}
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	h := apiadmin.NewHandler(signup.NewService(users, meta, gen, nil, nil, nil), role.NewService(roles, assigns, inner, gen), meta, users, gen, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	files := testutil.NewMockDriveFileRepository()
	owner, ip := "owner", "192.0.2.7"
	require.NoError(t, files.Create(&model.DriveFile{ID: "f", UserID: &owner, Type: "image/png", RequestIP: &ip}))
	h.SetDriveFileRepo(files)
	for _, broken := range []bool{false, true} {
		meta.fail = broken
		body := doPost(h.DriveShowFile, `{"fileId":"f"}`, &model.User{ID: "me"}).Body.String()
		assert.Equal(t, !broken, strings.Contains(body, ip))
	}
}

// ownerLookupFails fails every lookup by ID.
type ownerLookupFails struct{ *testutil.MockUserRepository }

func (ownerLookupFails) FindByID(string) (*model.User, error) {
	return nil, errors.New("connection reset")
}

// 所有者を読めないときも、アップロード元の IP を伏せる。
func TestDriveShowFile_HidesIPWhenOwnerCannotBeRead(t *testing.T) {
	users, roles, meta := testutil.NewMockUserRepository(), testutil.NewMockRoleRepository(), testutil.NewMockMetaRepository()
	meta.Meta = &model.Meta{ID: "x"}
	assigns := testutil.NewMockRoleAssignmentRepository(roles)
	roles.Roles["mod"] = &model.Role{ID: "mod", IsModerator: true, Policies: datatypes.JSON(`{"canSearchIpHistory":{"useDefault":false,"priority":0,"value":true}}`)}
	assigns.Assignments["me:mod"] = &model.RoleAssignment{ID: "a1", UserID: "me", RoleID: "mod"}
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	h := apiadmin.NewHandler(signup.NewService(users, meta, gen, nil, nil, nil), role.NewService(roles, assigns, meta, gen), meta, ownerLookupFails{users}, gen, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	files := testutil.NewMockDriveFileRepository()
	owner, ip := "owner", "192.0.2.7"
	require.NoError(t, files.Create(&model.DriveFile{ID: "f", UserID: &owner, Type: "image/png", RequestIP: &ip}))
	h.SetDriveFileRepo(files)
	rec := doPost(h.DriveShowFile, `{"fileId":"f"}`, &model.User{ID: "me"})
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), ip)
}
