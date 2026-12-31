package following

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

// primingRoles records the batches of users whose roles are read together.
type primingRoles struct{ batches [][]string }

func (p *primingRoles) LookupUserRoles(string) []*model.Role { return nil }
func (p *primingRoles) PrimeUserRoles(ids []string)          { p.batches = append(p.batches, ids) }

func TestPackRows_PrimeRolesInOneBatch(t *testing.T) {
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	for _, n := range []int{2, 4} {
		h, repo := newTestHandler(t)
		h.SetIDGen(gen)
		addUser(repo, "me", false)
		var requests []*model.FollowRequest
		var silent []*model.SilentFollow
		var followers []string
		for _, uid := range []string{"a", "b", "c", "d"}[:n] {
			addUser(repo, uid, false)
			followers = append(followers, uid)
			requests = append(requests, &model.FollowRequest{ID: "r" + uid, FollowerID: uid, FolloweeID: "me"})
			silent = append(silent, &model.SilentFollow{ID: "s" + uid, FollowerID: uid, FolloweeID: "me"})
		}
		roles := &primingRoles{}
		h.entityPacker = entity.NewPacker(nil, entity.PackerDeps{UserRoles: roles})

		items, err := h.packRequests(requests)
		require.NoError(t, err)
		require.Len(t, items, n)
		assert.Equal(t, "a", items[0].Follower.ID)
		assert.Equal(t, "me", items[0].Followee.ID)
		silentItems, err := h.packSilent(silent)
		require.NoError(t, err)
		require.Len(t, silentItems, n)
		require.Len(t, roles.batches, 2)
		assert.ElementsMatch(t, append([]string{"me"}, followers...), roles.batches[0])
		assert.ElementsMatch(t, followers, roles.batches[1])
	}
}
