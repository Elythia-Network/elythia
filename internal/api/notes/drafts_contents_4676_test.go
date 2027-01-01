package notes

import (
	"encoding/json"
	"net/http"
	"testing"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Contents that are gone are not a failure (#4676): the draft is still listed,
// with null or without the key, like upstream.
func TestDraftsList_MissingContentsAreNotAnError(t *testing.T) {
	h, repo := newDraftHandlerWithRepo()
	noteRepo := testutil.NewMockNoteRepository()
	h.noteRepo = noteRepo
	h.queryService = corenote.NewQueryService(noteRepo, testutil.NewMockFollowingRepository())
	h.channelRepo = testutil.NewMockChannelRepository()
	h.driveFileRepo = testutil.NewMockDriveFileRepository()
	gone := "gone"
	repo.drafts["d1"] = &model.NoteDraft{ID: "d1", UserID: "u1", Visibility: "public", FileIDs: model.StringArray{gone}, ReplyID: &gone, RenoteID: &gone, ChannelID: &gone}

	rec := postDraft(h.DraftsList, `{}`, &model.User{ID: "u1"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var rows []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, []any{}, rows[0]["files"])
	assert.Nil(t, rows[0]["reply"])
	assert.Nil(t, rows[0]["renote"])
	assert.NotContains(t, rows[0], "channel")
	assert.Equal(t, gone, rows[0]["replyId"])
}
