package i

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// Favorites of a note whose local author deleted their account are dropped
// (#3207): the note stays when canPurgeAccount is false, while physical
// deletion used to remove the favorite with it. A favorite of a note that
// quotes such a note is dropped as well, as the timelines do.
func TestFavorites_DropsDeletedLocalAuthor(t *testing.T) {
	h, _ := newExtraHandler(t)
	favRepo := testutil.NewMockNoteFavoriteRepository()
	gone := &model.User{ID: "gone", IsDeleted: true}
	goneNote := &model.Note{ID: "n-gone", UserID: gone.ID, User: gone, Visibility: "public"}
	favRepo.Favorites["u1:n-gone"] = &model.NoteFavorite{ID: "f1", UserID: "u1", NoteID: "n-gone", Note: goneNote}
	favRepo.Favorites["u1:n-quote"] = &model.NoteFavorite{
		ID: "f2", UserID: "u1", NoteID: "n-quote",
		Note: &model.Note{ID: "n-quote", UserID: "ok", User: &model.User{ID: "ok"}, Visibility: "public", RenoteID: &goneNote.ID, Renote: goneNote},
	}
	favRepo.Favorites["u1:n-ok"] = &model.NoteFavorite{
		ID: "f3", UserID: "u1", NoteID: "n-ok",
		Note: &model.Note{ID: "n-ok", UserID: "ok", User: &model.User{ID: "ok"}, Visibility: "public"},
	}
	h.SetFavoriteRepo(favRepo)

	rec := postExtra(h.Favorites, `{}`, &model.User{ID: "u1"})
	require.Equal(t, http.StatusOK, rec.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	assert.Equal(t, "n-ok", resp[0]["noteId"])
}
