package ap

import (
	"net/http"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// A local user who deleted their account keeps their row and notes when
// canPurgeAccount is false (#3207). The notes must not be served to other
// servers, which already received Delete(actor). The suspension flag is left
// unset so the test fails if only a suspended-user check hides them.
func TestNoteFetch_DeletedLocalAuthorIsNotFound(t *testing.T) {
	for _, tt := range []struct {
		name    string
		handler func(h *Handler) echo.HandlerFunc
	}{
		{"note", func(h *Handler) echo.HandlerFunc { return h.Note }},
		{"activity", func(h *Handler) echo.HandlerFunc { return h.NoteActivity }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, _, noteRepo, _ := newHandler(t)
			gone := &model.User{ID: "gone", Username: "gone", IsDeleted: true}
			noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: gone.ID, User: gone, Text: ptr("retained"), Visibility: model.NoteVisibilityPublic}

			c, rec := newReq(t, "id", "n1")
			require.NoError(t, tt.handler(h)(c))
			assert.Equal(t, http.StatusNotFound, rec.Code)
			assert.NotContains(t, rec.Body.String(), "retained")
		})
	}
}

func TestAPIShow_HidesNoteOfDeletedLocalAuthor(t *testing.T) {
	h, _, noteRepo, _ := newHandler(t)
	h.SetModeratorChecker(moderatorSet{"mod": true})
	gone := &model.User{ID: "gone", Username: "gone", IsDeleted: true}
	noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: gone.ID, User: gone, Text: ptr("retained"), Visibility: model.NoteVisibilityPublic}

	for _, viewer := range []*model.User{nil, {ID: "viewer"}} {
		rec := postJSONAs(h.APIShow, viewer, `{"uri":"https://example.com/notes/n1"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "NO_SUCH_OBJECT")
		assert.NotContains(t, rec.Body.String(), "retained")
	}

	rec := postJSONAs(h.APIShow, &model.User{ID: "mod"}, `{"uri":"https://example.com/notes/n1"}`)
	assert.Equal(t, http.StatusOK, rec.Code, "moderators still see the note, as in notes/show")
	assert.Contains(t, rec.Body.String(), "retained")
}

// The outbox, featured and follow collections of a local user who deleted
// their account answer 404, as the actor does. The rows are kept (#3207), so
// the collections would otherwise still list the notes and follows (#4385).
func TestCollections_DeletedLocalUserIs404(t *testing.T) {
	gone := func() *model.User {
		return &model.User{ID: "gone", Username: "gone", FederationStatus: model.FederationStatusOn, IsDeleted: true}
	}
	t.Run("outbox", func(t *testing.T) {
		h, userRepo, noteRepo := newHandlerWithOutbox(t)
		u := gone()
		userRepo.Users[u.ID] = u
		noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: u.ID, User: u, Visibility: model.NoteVisibilityPublic}
		c, rec := newReqQuery(t, "id", u.ID, "page=true")
		require.NoError(t, h.Outbox(c))
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})
	t.Run("featured", func(t *testing.T) {
		h, userRepo, noteRepo, piningRepo := newHandlerWithPining(t)
		u := gone()
		userRepo.Users[u.ID] = u
		noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: u.ID, User: u, Visibility: model.NoteVisibilityPublic}
		require.NoError(t, piningRepo.Create(&model.UserNotePining{ID: "p1", UserID: u.ID, NoteID: "n1"}))
		c, rec := newReq(t, "id", u.ID)
		require.NoError(t, h.Featured(c))
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})
	for _, followers := range []bool{true, false} {
		t.Run(map[bool]string{true: "followers", false: "following"}[followers], func(t *testing.T) {
			h, userRepo, _ := newHandlerWithFollowing(t)
			u := gone()
			userRepo.Users[u.ID] = u
			userRepo.Profiles[u.ID] = &model.UserProfile{UserID: u.ID, FollowersVisibility: model.FollowingVisibilityPublic, FollowingVisibility: model.FollowingVisibilityPublic}
			c, rec := newReq(t, "id", u.ID)
			if followers {
				require.NoError(t, h.Followers(c))
			} else {
				require.NoError(t, h.Following(c))
			}
			assert.Equal(t, http.StatusNotFound, rec.Code)
		})
	}
}
