package users

import (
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

func TestPackLites_PrimesRolesInOneBatch(t *testing.T) {
	users := []*model.User{{ID: "u1"}, {ID: "u2"}, {ID: "u3"}}
	ids := []string{"u1", "u2", "u3"}
	for _, n := range []int{2, 3} {
		h, _ := newTestHandler(t)
		roles := &primingRoles{}
		h.entityPacker = entity.NewPacker(nil, entity.PackerDeps{UserRoles: roles})
		require.Len(t, h.packLites(users[:n]), n)
		assert.Equal(t, [][]string{ids[:n]}, roles.batches)
	}
}
