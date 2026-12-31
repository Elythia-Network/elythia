package renotemute

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
)

// primingRoles records the batches of users whose roles are read together.
type primingRoles struct{ batches [][]string }

func (p *primingRoles) LookupUserRoles(string) []*model.Role { return nil }
func (p *primingRoles) PrimeUserRoles(ids []string)          { p.batches = append(p.batches, ids) }

func TestList_PrimesRolesInOneBatch(t *testing.T) {
	host := "remote.example"
	for _, n := range []int{2, 4} {
		h, userRepo := newHandler(t)
		ids := []string{"a", "b", "c", "d"}[:n]
		var rows []*model.RenoteMuting
		for _, uid := range ids {
			userRepo.Users[uid] = &model.User{ID: uid, Username: uid}
			rows = append(rows, &model.RenoteMuting{ID: "r" + uid, MuteeID: uid})
		}
		// UserDetailedのrolesはリモートの利用者にも出すので、リモートも温める。
		userRepo.Users["b"].Host = &host
		roles := &primingRoles{}
		h.entityPacker = entity.NewPacker(nil, entity.PackerDeps{UserRoles: roles})
		packed, err := h.fetchMuteeMap(context.Background(), &model.User{ID: "me"}, rows)
		require.NoError(t, err)
		require.Len(t, packed, n)
		require.Len(t, roles.batches, 1)
		assert.ElementsMatch(t, ids, roles.batches[0])
	}
}
