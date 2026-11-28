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
