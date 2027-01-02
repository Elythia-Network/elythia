package role_test

import (
	"context"
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/elythia-network/elythia/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

var errPrivilegeRead = errors.New("connection refused")

type failingAssignments struct {
	*testutil.MockRoleAssignmentRepository
}

func (failingAssignments) ListByUser(string) ([]*model.RoleAssignment, error) {
	return nil, errPrivilegeRead
}

type failingRoleList struct {
	*testutil.MockRoleRepository
}

func (failingRoleList) List() ([]*model.Role, error) { return nil, errPrivilegeRead }

type failingPrivilegeUsers struct {
	*testutil.MockUserRepository
}

func (failingPrivilegeUsers) FindByID(string) (*model.User, error) { return nil, errPrivilegeRead }

// The checked forms tell "no privilege" from "could not be read" (#4681), and
// answer like IsModerator / HasRolePolicy otherwise.
func TestPrivilegesChecked(t *testing.T) {
	const key = role.PolicyCanManageCustomEmojis
	root := "root"
	grant := datatypes.JSON(`{"` + key + `":{"useDefault":false,"priority":0,"value":true}}`)
	type mocks struct {
		roles   *testutil.MockRoleRepository
		assigns *testutil.MockRoleAssignmentRepository
		meta    *testutil.MockMetaRepository
	}
	setup := func(t *testing.T) (mocks, id.Generator) {
		t.Helper()
		_, roles, assigns, meta := newTestService(t)
		for uid, r := range map[string]*model.Role{
			"mod":   {ID: "r_mod", IsModerator: true},
			"admin": {ID: "r_admin", IsAdministrator: true},
			"emoji": {ID: "r_emoji", Policies: grant},
		} {
			roles.Roles[r.ID] = r
			assigns.Assignments[uid+":"+r.ID] = &model.RoleAssignment{ID: "a_" + uid, UserID: uid, RoleID: r.ID}
		}
		meta.Meta.RootUserID = &root
		idGen, err := id.NewGenerator("aidx")
		require.NoError(t, err)
		return mocks{roles, assigns, meta}, idGen
	}
	check := func(t *testing.T, svc *role.Service, user string, mod, policy bool) {
		t.Helper()
		got, err := svc.IsModeratorChecked(user)
		require.NoError(t, err, user)
		assert.Equal(t, mod, got, "%s moderator", user)
		assert.Equal(t, svc.IsModerator(user), got, user)
		got, err = svc.HasRolePolicyChecked(user, key)
		require.NoError(t, err, user)
		assert.Equal(t, policy, got, "%s policy", user)
		assert.Equal(t, svc.HasRolePolicy(user, key), got, user)
	}
	fails := func(t *testing.T, svc *role.Service, user string) {
		t.Helper()
		got, err := svc.IsModeratorChecked(user)
		require.ErrorIs(t, err, errPrivilegeRead)
		assert.False(t, got)
		got, err = svc.HasRolePolicyChecked(user, key)
		require.ErrorIs(t, err, errPrivilegeRead)
		assert.False(t, got)
	}

	t.Run("readable", func(t *testing.T) {
		m, idGen := setup(t)
		svc := role.NewService(m.roles, m.assigns, m.meta, idGen)
		check(t, svc, root, true, true)
		check(t, svc, "admin", true, true)
		check(t, svc, "mod", true, false)
		check(t, svc, "emoji", false, true)
		check(t, svc, "plain", false, false)
	})
	t.Run("assignments unreadable", func(t *testing.T) {
		m, idGen := setup(t)
		svc := role.NewService(m.roles, failingAssignments{m.assigns}, m.meta, idGen)
		fails(t, svc, "mod")
		check(t, svc, root, true, true)
	})
	// 条件つきロールの読み取りの失敗は、GetUserRoles からは見えない。
	t.Run("conditional roles unreadable", func(t *testing.T) {
		m, idGen := setup(t)
		svc := role.NewService(failingRoleList{m.roles}, m.assigns, m.meta, idGen)
		fails(t, svc, "plain")
		got, err := svc.IsModeratorChecked("mod")
		require.NoError(t, err, "割り当て済みのロールで答えが決まる")
		assert.True(t, got)
		got, err = svc.HasRolePolicyChecked("admin", key)
		require.NoError(t, err)
		assert.True(t, got)
	})
	// root かどうかを確かめられないときも、ほかのロールで決まれば答える。
	t.Run("meta unreadable", func(t *testing.T) {
		m, idGen := setup(t)
		m.meta.FetchErr = errPrivilegeRead
		svc := role.NewService(m.roles, m.assigns, m.meta, idGen)
		fails(t, svc, root)
		got, err := svc.IsModeratorChecked("mod")
		require.NoError(t, err)
		assert.True(t, got)
	})
	t.Run("user unreadable", func(t *testing.T) {
		m, idGen := setup(t)
		m.meta.Meta.RootUserID = nil
		svc := role.NewService(m.roles, m.assigns, m.meta, idGen)
		svc.SetUserRepo(failingPrivilegeUsers{testutil.NewMockUserRepository()})
		fails(t, svc, "plain")
	})
	// プラグインの失敗では、本体のロールで答える (HasRolePolicy と同じ)。
	t.Run("plugin provider fails", func(t *testing.T) {
		m, idGen := setup(t)
		svc := role.NewService(m.roles, m.assigns, m.meta, idGen)
		registerProvider(t, svc, "p", []string{key}, func(context.Context, plugin.EffectivePolicyRequest) ([]plugin.EffectivePolicyContribution, error) {
			return nil, errors.New("plugin is broken")
		})
		_, err := svc.GetUserPoliciesCheckedForKeys("emoji", key)
		require.ErrorIs(t, err, role.ErrEffectivePolicyProvider)
		check(t, svc, "emoji", false, true)
		check(t, svc, "plain", false, false)
	})
	t.Run("plugin providers conflict", func(t *testing.T) {
		m, idGen := setup(t)
		m.roles.Roles["r_emoji"].Target = model.RoleTargetManual
		svc := role.NewService(m.roles, m.assigns, m.meta, idGen)
		for _, name := range []string{"level-a", "level-b"} {
			registerProvider(t, svc, name, []string{key}, func(_ context.Context, req plugin.EffectivePolicyRequest) ([]plugin.EffectivePolicyContribution, error) {
				return []plugin.EffectivePolicyContribution{{Key: key, Value: false, ReplaceRoleID: req.ActiveAssignments[0].RoleID}}, nil
			})
		}
		_, err := svc.GetUserPoliciesCheckedForKeys("emoji", key)
		require.ErrorIs(t, err, role.ErrEffectivePolicyReplacementConflict)
		check(t, svc, "emoji", false, true)
	})
	// 土台のポリシーが分からなければ、権限が無いとは言えない。
	t.Run("base policies undecodable", func(t *testing.T) {
		m, idGen := setup(t)
		m.meta.Meta.Policies = datatypes.JSON(`[]`)
		svc := role.NewService(m.roles, m.assigns, m.meta, idGen)
		got, err := svc.HasRolePolicyChecked("plain", key)
		require.Error(t, err)
		assert.False(t, got)
		got, err = svc.HasRolePolicyChecked("admin", key)
		require.NoError(t, err)
		assert.True(t, got)
	})
}
