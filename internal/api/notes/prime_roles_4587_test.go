package notes

import (
	"net/http"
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

func TestReactions_PrimesRolesInOneBatch(t *testing.T) {
	for _, n := range []int{2, 4} {
		h, noteRepo, reactRepo := newReactionHandler(t)
		seedReactionNote(noteRepo, "n1", "public")
		ids := []string{"a", "b", "c", "d"}[:n]
		for _, uid := range ids {
			require.NoError(t, reactRepo.Create(&model.NoteReaction{ID: "r" + uid, NoteID: "n1", UserID: uid, Reaction: "x", User: &model.User{ID: uid, Username: uid}}))
		}
		roles := &primingRoles{}
		h.entityPacker = entity.NewPacker(nil, entity.PackerDeps{UserRoles: roles})
		c, rec := newJSONRequest(t, "/api/notes/reactions", `{"noteId":"n1"}`)
		require.NoError(t, h.Reactions(c))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, roles.batches, 1)
		assert.ElementsMatch(t, ids, roles.batches[0])
	}
}
