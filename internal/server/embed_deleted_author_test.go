package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// The embed of a note whose local author deleted their account (#3207 keeps
// the note when canPurgeAccount is false) renders the same shell as a missing
// note.
func TestEmbedNote_DeletedLocalAuthorIsNotEmbedded(t *testing.T) {
	gone := &model.User{ID: "gone", IsDeleted: true}
	for _, tt := range []struct {
		name      string
		note      *model.Note
		wantEmbed bool
	}{
		{"active author", &model.Note{ID: "n1", UserID: "u1", User: &model.User{ID: "u1"}, Visibility: model.NoteVisibilityPublic}, true},
		{"deleted author", &model.Note{ID: "n1", UserID: gone.ID, User: gone, Visibility: model.NoteVisibilityPublic}, false},
		{"quote of a deleted author", &model.Note{ID: "n1", UserID: "u1", User: &model.User{ID: "u1"}, Visibility: model.NoteVisibilityPublic, Renote: &model.Note{ID: "n0", UserID: gone.ID, User: gone}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			noteRepo := testutil.NewMockNoteRepository()
			noteRepo.Notes["n1"] = tt.note
			h := newEmbedHandlers(&config.Config{URL: "https://local.example"}, testutil.NewMockMetaRepository(), nil, nil, nil, nil, nil, EmbedDeps{
				NoteRepo: noteRepo,
				PackNote: func(*echo.Context, *model.Note) (any, error) { return map[string]string{"id": "packed-n1"}, nil },
			})
			e := echo.New()
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(http.MethodGet, "/embed/notes/n1", nil), rec)
			c.SetPathValues(echo.PathValues{{Name: "note", Value: "n1"}})
			require.NoError(t, h.Note(c))
			assert.Equal(t, tt.wantEmbed, strings.Contains(rec.Body.String(), "packed-n1"))
		})
	}
}
