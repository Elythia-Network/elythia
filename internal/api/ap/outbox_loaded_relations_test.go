package ap

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// ノートと一緒に読んだリノート先は、引き直さない (#4585)。
func TestOutbox_UsesTheLoadedRenoteTarget(t *testing.T) {
	h, users, notes := newHandlerWithOutbox(t)
	users.Users["u1"] = &model.User{ID: "u1", Username: "alice", NotesCount: 1}
	target := &model.Note{ID: "target", UserID: "u1", Visibility: model.NoteVisibilityPublic}
	notes.Notes["target"] = target
	rid, reply, text := "target", "target", "re"
	notes.Notes["renote"] = &model.Note{ID: "renote", UserID: "u1", Visibility: model.NoteVisibilityPublic, RenoteID: &rid, Renote: target}
	notes.Notes["reply"] = &model.Note{ID: "reply", UserID: "u1", Text: &text, Visibility: model.NoteVisibilityPublic, ReplyID: &reply, Reply: target}
	counted := &countingAPNoteRepository{MockNoteRepository: notes, findByIDCalls: map[string]int{}}
	h.SetNoteRepo(counted)
	h.renderer.SetNoteResolver(counted)
	h.SetLocalFederationObserver(&localFederationObserverStub{available: true})

	c, rec := newReqQuery(t, "id", "u1", "page=true")
	require.NoError(t, h.Outbox(c))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"type":"Announce"`)
	assert.Contains(t, rec.Body.String(), `"inReplyTo"`)
	assert.Zero(t, counted.findByIDCalls["target"])
}
