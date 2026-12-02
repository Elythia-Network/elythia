package notes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

func callUpdate(t *testing.T, h *Handler, user *model.User, body string) (int, map[string]any) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/api/notes/update", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	setAuthUser(c, user)
	require.NoError(t, h.Update(c))
	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return rec.Code, resp
}

func plantUpdateNotes(noteRepo *testutil.MockNoteRepository) {
	text := "before"
	target := "n-other"
	noteRepo.Notes["n-own"] = &model.Note{ID: "n-own", UserID: "user1", Text: &text, Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}"))}
	noteRepo.Notes["n-other"] = &model.Note{ID: "n-other", UserID: "user2", Text: &text, Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}"))}
	noteRepo.Notes["n-renote"] = &model.Note{ID: "n-renote", UserID: "user1", RenoteID: &target, Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}"))}
}

// #4319: notes/update returns the edited note as updatedNote, with its edit time.
func TestUpdate_Success(t *testing.T) {
	h, noteRepo := newTestHandler(t)
	plantUpdateNotes(noteRepo)
	user := &model.User{ID: "user1", Username: "testuser", AvatarDecorations: datatypes.JSON([]byte("[]"))}

	code, resp := callUpdate(t, h, user, `{"noteId":"n-own","text":"after"}`)
	require.Equal(t, http.StatusOK, code, resp)
	updated, ok := resp["updatedNote"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "after", updated["text"])
	assert.NotEmpty(t, updated["updatedAt"])
}

// #4319: the errors notes/update maps from the service and its own input checks.
func TestUpdate_Errors(t *testing.T) {
	h, noteRepo := newTestHandler(t)
	plantUpdateNotes(noteRepo)
	user := &model.User{ID: "user1", Username: "testuser", AvatarDecorations: datatypes.JSON([]byte("[]"))}

	for _, tc := range []struct {
		name, body, code, id string
	}{
		{"missing noteId", `{"text":"x"}`, "INVALID_PARAM", ""},
		{"text too long", `{"noteId":"n-own","text":"` + strings.Repeat("a", 3001) + `"}`, "INVALID_PARAM", ""},
		{"too many files", `{"noteId":"n-own","text":"x","fileIds":["1","2","3","4","5","6","7","8","9","10","11","12","13","14","15","16","17"]}`, "INVALID_PARAM", ""},
		{"no such note", `{"noteId":"missing","text":"x"}`, "NO_SUCH_NOTE", ""},
		{"not the author", `{"noteId":"n-other","text":"x"}`, "ACCESS_DENIED", "cd802716-ca7d-4d86-bc55-abad8c6e568c"},
		{"pure renote", `{"noteId":"n-renote","text":"x"}`, "CANNOT_EDIT_PURE_RENOTE", "0f4f5fff-5fbe-4cc2-8c03-a3dfe79306cc"},
		{"no content", `{"noteId":"n-own"}`, "INVALID_PARAM", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := callUpdate(t, h, user, tc.body)
			assert.Equal(t, http.StatusBadRequest, code)
			e, _ := resp["error"].(map[string]any)
			require.NotNil(t, e, resp)
			assert.Equal(t, tc.code, e["code"])
			if tc.id != "" {
				assert.Equal(t, tc.id, e["id"])
			}
		})
	}
	assert.Equal(t, "before", *noteRepo.Notes["n-own"].Text, "断った編集は書かない")
}

// laggingReplicaUpdateRepo answers replica reads with the note as it was
// before the edit; the primary reads see the edit.
type laggingReplicaUpdateRepo struct{ *testutil.MockNoteRepository }

func (r *laggingReplicaUpdateRepo) FindByIDWithRelations(id string) (*model.Note, error) {
	n, err := r.MockNoteRepository.FindByIDWithRelations(id)
	if err != nil {
		return nil, err
	}
	c := *n
	stale := "before"
	c.Text = &stale
	return &c, nil
}

// #4319: the response is read from the primary, so a lagging replica does not
// return the text from before the edit.
func TestUpdate_ResponseReadsPrimary(t *testing.T) {
	mock := testutil.NewMockNoteRepository()
	plantUpdateNotes(mock)
	h := newHandlerWithRepos(t, &laggingReplicaUpdateRepo{mock}, testutil.NewMockPollRepository())
	user := &model.User{ID: "user1", Username: "testuser", AvatarDecorations: datatypes.JSON([]byte("[]"))}

	code, resp := callUpdate(t, h, user, `{"noteId":"n-own","text":"after"}`)
	require.Equal(t, http.StatusOK, code, resp)
	updated, _ := resp["updatedNote"].(map[string]any)
	assert.Equal(t, "after", updated["text"])
}
