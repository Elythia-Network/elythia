package ap

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type fileResolverFunc func(ids []string) ([]*model.DriveFile, error)

func (f fileResolverFunc) FindByIDs(ids []string) ([]*model.DriveFile, error) { return f(ids) }

// A read that fails while a note is rendered answers 500 instead of a note
// without its attachments, which the peer would store as the real one.
func TestNoteEndpoints_FailedReadWhileRenderingIs500(t *testing.T) {
	setup := func(t *testing.T, fileErr error) *Handler {
		h, userRepo, noteRepo, piningRepo := newHandlerWithPining(t)
		h.SetNoteRepo(noteRepo)
		h.localHost = "example.com"
		author := &model.User{ID: "u1", Username: "alice"}
		userRepo.Users[author.ID] = author
		text := "hi"
		noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: author.ID, User: author, Text: &text,
			Visibility: model.NoteVisibilityPublic, FileIDs: model.StringArray{"f1"}}
		require.NoError(t, piningRepo.Create(&model.UserNotePining{ID: "p1", UserID: author.ID, NoteID: "n1"}))
		h.renderer.SetFileResolver(fileResolverFunc(func([]string) ([]*model.DriveFile, error) { return nil, fileErr }))
		return h
	}
	endpoints := map[string]func(t *testing.T, h *Handler) int{
		"note": func(t *testing.T, h *Handler) int {
			c, rec := newReq(t, "id", "n1")
			require.NoError(t, h.Note(c))
			return rec.Code
		},
		"activity": func(t *testing.T, h *Handler) int {
			c, rec := newReq(t, "id", "n1")
			require.NoError(t, h.NoteActivity(c))
			return rec.Code
		},
		"featured": func(t *testing.T, h *Handler) int {
			c, rec := newReq(t, "id", "u1")
			require.NoError(t, h.Featured(c))
			return rec.Code
		},
		"outbox": func(t *testing.T, h *Handler) int {
			c, rec := newReqQuery(t, "id", "u1", "page=true")
			require.NoError(t, h.Outbox(c))
			return rec.Code
		},
		"ap/get": func(t *testing.T, h *Handler) int {
			req := httptest.NewRequest(http.MethodPost, "/api/ap/get", strings.NewReader(`{"uri":"https://example.com/notes/n1"}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(req, rec)
			require.NoError(t, h.APIGet(c))
			return rec.Code
		},
	}
	for name, call := range endpoints {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, http.StatusOK, call(t, setup(t, nil)))
			assert.Equal(t, http.StatusInternalServerError, call(t, setup(t, assert.AnError)))
		})
	}
}

// A pure renote whose target cannot be read is not served as a Create of an
// empty note.
func TestNoteActivity_FailedRenoteTargetReadIs500(t *testing.T) {
	h, _, noteRepo, _ := newHandler(t)
	broken := testutil.NewMockNoteRepository()
	h.SetNoteRepo(broken)
	target := "t1"
	noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "u1", Visibility: model.NoteVisibilityPublic, RenoteID: &target}
	call := func() int {
		c, rec := newReq(t, "id", "n1")
		require.NoError(t, h.NoteActivity(c))
		return rec.Code
	}
	assert.Equal(t, http.StatusOK, call(), "a missing target still falls back to a Create")
	broken.FindErr = assert.AnError
	assert.Equal(t, http.StatusInternalServerError, call())
}
