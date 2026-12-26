package drive

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// brokenDriveFileRepo fails every list, count and bulk write like a database
// outage.
type brokenDriveFileRepo struct {
	*testutil.MockDriveFileRepository
}

func (brokenDriveFileRepo) UsageByUser(string) (int64, error) { return 0, errDB4577 }
func (brokenDriveFileRepo) ListByUser(string, *string, bool, string, string, string, string, int) ([]*model.DriveFile, error) {
	return nil, errDB4577
}
func (brokenDriveFileRepo) FindByName(string, string, *string) ([]*model.DriveFile, error) {
	return nil, errDB4577
}
func (brokenDriveFileRepo) ExistsByMD5(string, string) (bool, error) { return false, errDB4577 }
func (brokenDriveFileRepo) UpdateBulkFolder(string, []string, *string) error {
	return errDB4577
}

type brokenDriveFolderRepo struct {
	*testutil.MockDriveFolderRepository
}

func (brokenDriveFolderRepo) ListByUser(string, *string, string, string, int) ([]*model.DriveFolder, error) {
	return nil, errDB4577
}
func (brokenDriveFolderRepo) FindByName(string, string, *string) ([]*model.DriveFolder, error) {
	return nil, errDB4577
}

// A database failure must not read as an empty list, zero usage or a finished
// move (#4577).
func TestDrive_ListAndMoveDBFailureIs500(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		handler    func(*Handler) func(*echo.Context) error
		wantOK     int
	}{
		{"drive", `{}`, func(h *Handler) func(*echo.Context) error { return h.Usage }, http.StatusOK},
		{"drive/files", `{}`, func(h *Handler) func(*echo.Context) error { return h.FilesList }, http.StatusOK},
		{"drive/files/find", `{"name":"a"}`, func(h *Handler) func(*echo.Context) error { return h.FilesFind }, http.StatusOK},
		{"drive/files/check-existence", `{"md5":"m"}`, func(h *Handler) func(*echo.Context) error { return h.FilesCheckExistence }, http.StatusOK},
		{"drive/files/move-bulk", `{"fileIds":["f1"]}`, func(h *Handler) func(*echo.Context) error { return h.FilesMoveBulk }, http.StatusNoContent},
		{"drive/stream", `{}`, func(h *Handler) func(*echo.Context) error { return h.Stream }, http.StatusOK},
		{"drive/folders", `{}`, func(h *Handler) func(*echo.Context) error { return h.FoldersList }, http.StatusOK},
		{"drive/folders/find", `{"name":"a"}`, func(h *Handler) func(*echo.Context) error { return h.FoldersFind }, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, files, folders := newHandlerWithRepos(t)
			run := func() (int, string) {
				c, rec := newJSONReq(t, tt.body)
				setUser(c, "u1")
				require.NoError(t, tt.handler(h)(c))
				return rec.Code, rec.Body.String()
			}
			code, body := run()
			require.Equal(t, tt.wantOK, code, body)

			h.SetRepos(brokenDriveFileRepo{files}, brokenDriveFolderRepo{folders}, testutil.NewMockNoteRepository())
			code, body = run()
			assert.Equal(t, http.StatusInternalServerError, code, body)
		})
	}
}

type brokenAttachedNotesRepo struct {
	*testutil.MockNoteRepository
}

func (brokenAttachedNotesRepo) ListByFileID(string, string, string, int) ([]*model.Note, error) {
	return nil, errDB4577
}

func TestFilesAttachedNotes_DBFailureIs500(t *testing.T) {
	h, files, folders := newHandlerWithRepos(t)
	owner := "u1"
	files.Files["f1"] = &model.DriveFile{ID: "f1", UserID: &owner}
	run := func(notes repository.NoteRepository) int {
		h.SetRepos(files, folders, notes)
		c, rec := newJSONReq(t, `{"fileId":"f1"}`)
		setUser(c, owner)
		require.NoError(t, h.FilesAttachedNotes(c))
		return rec.Code
	}
	require.Equal(t, http.StatusOK, run(testutil.NewMockNoteRepository()))
	assert.Equal(t, http.StatusInternalServerError, run(brokenAttachedNotesRepo{testutil.NewMockNoteRepository()}))
}
