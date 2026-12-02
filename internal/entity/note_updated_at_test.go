package entity

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// #4318: an edited note carries updatedAt in the same format as createdAt,
// and an unedited note omits the key so upstream clients see the same shape.
func TestPackNote_UpdatedAt(t *testing.T) {
	idGen := newTestIDGen(t)
	base := func() *model.Note {
		return &model.Note{
			ID:         idGen.Generate(time.Now()),
			UserID:     "user1",
			Visibility: model.NoteVisibilityPublic,
			Reactions:  datatypes.JSON([]byte("{}")),
		}
	}

	t.Run("edited", func(t *testing.T) {
		n := base()
		edited := time.Date(2026, 12, 2, 3, 4, 5, 678_900_000, time.FixedZone("JST", 9*60*60))
		n.UpdatedAt = &edited
		got := currentPacker().PackNote(n, idGen)
		require.NotNil(t, got.UpdatedAt)
		assert.Equal(t, "2026-12-01T18:04:05.678Z", *got.UpdatedAt)
	})
	t.Run("not edited", func(t *testing.T) {
		got := currentPacker().PackNote(base(), idGen)
		raw, err := json.Marshal(got)
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		assert.NotContains(t, m, "updatedAt")
	})
}
