package clips

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// The notes of a local user who deleted their account stay when
// canPurgeAccount is false (#3207). They are dropped from clips, where
// physical deletion used to remove the clip entry with the note.
func TestNotes_DeletedLocalAuthorFiltered(t *testing.T) {
	h, repo, noteRepo, notes := newHandler(t)
	repo.Clips["c1"] = &model.Clip{ID: "c1", UserID: "alice", IsPublic: true}
	notes.Notes["n1"] = &model.Note{ID: "n1", UserID: "gone", User: &model.User{ID: "gone", IsDeleted: true}, Visibility: model.NoteVisibilityPublic}
	notes.Notes["n2"] = &model.Note{ID: "n2", UserID: "ok", User: &model.User{ID: "ok"}, Visibility: model.NoteVisibilityPublic}
	noteRepo.Entries["cn1"] = &model.ClipNote{ID: "cn1", ClipID: "c1", NoteID: "n1"}
	noteRepo.Entries["cn2"] = &model.ClipNote{ID: "cn2", ClipID: "c1", NoteID: "n2"}

	c, rec := newReq(t, `{"clipId":"c1"}`)
	setUser(c, "viewer")
	require.NoError(t, h.Notes(c))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.NotContains(t, body, `"id":"n1"`, "deleted author must be filtered")
	assert.Contains(t, body, `"id":"n2"`)
}
