package role

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// Users who are looked up once, such as the authors of received notes, do not
// stay in the cache after their entries expire (#4557).
func TestUserRoleCache_SweepsExpiredEntries(t *testing.T) {
	svc, _, _ := newInternalServiceWithCountingRepo(t)
	now := time.Now()
	svc.userRoleCache["expired"] = &roleCacheEntry{expiresAt: now.Add(-time.Second)}
	svc.userRoleCache["fresh"] = &roleCacheEntry{expiresAt: now.Add(time.Minute)}

	// 掃いたばかりなら、引くたびに全体を見直さない。
	svc.userRoleCacheSweptAt = now.Add(-roleCacheTTL + time.Minute)
	_, err := svc.GetUserRoles("u1")
	require.NoError(t, err)
	assert.Contains(t, svc.userRoleCache, "expired")

	svc.userRoleCacheSweptAt = now.Add(-roleCacheTTL)
	_, err = svc.GetUserRoles("u2")
	require.NoError(t, err)
	assert.NotContains(t, svc.userRoleCache, "expired")
	for _, id := range []string{"fresh", "u1", "u2"} {
		assert.Contains(t, svc.userRoleCache, id)
	}
	assert.WithinDuration(t, now, svc.userRoleCacheSweptAt, time.Minute)
}

func TestUserRoleCache_IsBounded(t *testing.T) {
	svc, _, _ := newInternalServiceWithCountingRepo(t)
	expiresAt := time.Now().Add(time.Hour)
	for i := range maxUserRoleCacheEntries {
		svc.userRoleCache[strconv.Itoa(i)] = &roleCacheEntry{expiresAt: expiresAt}
	}
	_, err := svc.GetUserRoles("new")
	require.NoError(t, err)
	assert.Len(t, svc.userRoleCache, maxUserRoleCacheEntries)
	assert.Contains(t, svc.userRoleCache, "new")
}

func TestService_HasPublicRoleTimeline(t *testing.T) {
	for name, tc := range map[string]struct {
		roles []*model.Role
		want  bool
	}{
		"no roles":                  {nil, false},
		"private or not explorable": {[]*model.Role{{ID: "a", IsPublic: true}, {ID: "b", IsExplorable: true}}, false},
		"a public, explorable role": {[]*model.Role{{ID: "a"}, {ID: "b", IsPublic: true, IsExplorable: true}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			svc, roleRepo, _ := newInternalServiceWithCountingRepo(t)
			for _, r := range tc.roles {
				roleRepo.Roles[r.ID] = r
			}
			assert.Equal(t, tc.want, svc.HasPublicRoleTimeline())
		})
	}
	t.Run("roles cannot be read", func(t *testing.T) {
		svc, _, _ := newInternalServiceWithCountingRepo(t)
		svc.roleRepo = failingRoleList{svc.roleRepo}
		assert.True(t, svc.HasPublicRoleTimeline(), "読めないときに配信を止めた")
	})
}

type failingRoleList struct{ repository.RoleRepository }

func (failingRoleList) List() ([]*model.Role, error) { return nil, errors.New("db down") }
