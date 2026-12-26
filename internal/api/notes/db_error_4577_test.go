package notes

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

type existsFailNoteFavoriteRepo struct {
	*testutil.MockNoteFavoriteRepository
}

func (existsFailNoteFavoriteRepo) Exists(string, string) (bool, error) { return false, errDB4577 }

// notes/show must not answer a database failure with NO_SUCH_NOTE (#4577).
func TestShow_DBFailureIs500(t *testing.T) {
	h, noteRepo := newShowHandler(t)
	rec := postExtra(h.Show, `{"noteId":"n1"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "NO_SUCH_NOTE")

	noteRepo.FindErr = errDB4577
	rec = postExtra(h.Show, `{"noteId":"n1"}`, nil)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	_, ok := h.ShowForVisitor(context.Background(), "n1")
	assert.False(t, ok, "the page HTML must not embed a note that could not be read")
}

// notes/favorites/* must not guess when the note or the favorite cannot be
// read (#4577).
func TestFavorites_DBFailureIs500(t *testing.T) {
	me := &model.User{ID: "u1"}
	const body = `{"noteId":"n1"}`

	t.Run("create: note lookup", func(t *testing.T) {
		h, noteRepo, favs := newExtraHandler(t)
		noteRepo.FindErr = errDB4577
		assert.Equal(t, http.StatusInternalServerError, postExtra(h.FavoritesCreate, body, me).Code)
		assert.Empty(t, favs.Favorites)
	})
	t.Run("existence check", func(t *testing.T) {
		h, noteRepo, favs := newExtraHandler(t)
		noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "u1", Visibility: model.NoteVisibilityPublic}
		h.SetFavoriteRepo(existsFailNoteFavoriteRepo{favs})
		assert.Equal(t, http.StatusInternalServerError, postExtra(h.FavoritesCreate, body, me).Code)
		assert.Empty(t, favs.Favorites)
		assert.Equal(t, http.StatusInternalServerError, postExtra(h.FavoritesDelete, body, me).Code)
	})
}
