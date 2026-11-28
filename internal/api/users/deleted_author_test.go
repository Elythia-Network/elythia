package users

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/elythia-network/elythia/internal/testutil"
)

// postAs invokes handler with body, as viewer when non-nil.
func postAs(handler echo.HandlerFunc, body string, viewer *model.User) *httptest.ResponseRecorder {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if viewer != nil {
		c.Set(string(middleware.UserContextKey), viewer)
	}
	_ = handler(c)
	return rec
}

// The notes of a local user who deleted their account and whose row was kept
// (#3207) are hidden from everyone but moderators. The suspension flag is left
// unset so the test fails if only a suspended-user filter hides them.
func TestNotes_DeletedLocalUser(t *testing.T) {
	for _, tt := range []struct {
		name   string
		viewer *model.User
		want   int
	}{
		{"anonymous viewer", nil, 0},
		{"signed-in viewer", &model.User{ID: "viewer"}, 0},
		{"moderator", &model.User{ID: "mod"}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			h.SetModeratorChecker(modByID{id: "mod"})
			target := addTestUser(repo)
			target.IsDeleted = true
			idGen, _ := id.NewGenerator("aidx")
			noteRepo := h.noteRepo.(*testutil.MockNoteRepository)
			noteID := idGen.Generate(time.Now())
			text := "retained"
			noteRepo.Notes[noteID] = &model.Note{
				ID: noteID, UserID: target.ID, Text: &text,
				Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}")),
			}

			rec := postAs(h.Notes, `{"userId":"user1"}`, tt.viewer)
			require.Equal(t, http.StatusOK, rec.Code)
			var out []map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
			assert.Len(t, out, tt.want)
		})
	}
}

func TestReactions_DeletedLocalUser(t *testing.T) {
	for _, tt := range []struct {
		name     string
		viewer   *model.User
		wantCode int
	}{
		{"anonymous viewer", nil, http.StatusBadRequest},
		{"signed-in viewer", &model.User{ID: "viewer"}, http.StatusBadRequest},
		{"moderator", &model.User{ID: "mod"}, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, userRepo := newTestHandler(t)
			h.SetModeratorChecker(modByID{id: "mod"})
			h.SetUserRepo(userRepo)
			h.SetNoteReactionRepo(testutil.NewMockNoteReactionRepository())
			userRepo.Users["gone"] = &model.User{ID: "gone", IsDeleted: true}
			userRepo.Profiles["gone"] = &model.UserProfile{UserID: "gone", PublicReactions: true}

			rec := postAs(h.Reactions, `{"userId":"gone"}`, tt.viewer)
			assert.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			if tt.wantCode == http.StatusBadRequest {
				assert.Contains(t, rec.Body.String(), "NO_SUCH_USER")
			}
		})
	}
}
