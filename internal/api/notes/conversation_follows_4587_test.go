package notes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingFollows counts the reads that answer "does the viewer follow".
type countingFollows struct {
	*testutil.MockFollowingRepository
	calls int
}

func (r *countingFollows) Exists(followerID, followeeID string) (bool, error) {
	r.calls++
	return r.MockFollowingRepository.Exists(followerID, followeeID)
}

func (r *countingFollows) FilterFollowingsFromAnchor(anchorID string, candidates []string) ([]string, error) {
	r.calls++
	return r.MockFollowingRepository.FilterFollowingsFromAnchor(anchorID, candidates)
}

// フォロワー限定の祖先がいくつあっても、フォローは1回だけ引く (#4587)。見えない祖先は
// 落とさずに本文を伏せる。
func TestConversation_FollowLookupsDoNotGrowWithAncestors(t *testing.T) {
	for _, n := range []int{2, 9} {
		h, noteRepo, _, base := newExtraHandlerWithFollowing(t)
		follows := &countingFollows{MockFollowingRepository: base}
		h.queryService = corenote.NewQueryService(noteRepo, follows)
		seedPublicNote(noteRepo, "start")
		prev := noteRepo.Notes["start"]
		for i := range n {
			nid, author, text := fmt.Sprintf("anc%d", i), fmt.Sprintf("author%d", i), "body"
			prev.ReplyID = &nid
			prev = &model.Note{ID: nid, UserID: author, User: &model.User{ID: author, Username: author}, Text: &text, Visibility: model.NoteVisibilityFollowers}
			noteRepo.Notes[nid] = prev
			if i%2 == 0 {
				require.NoError(t, base.Create(&model.Following{ID: "f" + author, FollowerID: "viewer", FolloweeID: author}))
			}
		}

		rec := postExtra(h.Conversation, `{"noteId":"start"}`, &model.User{ID: "viewer"})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp []map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Len(t, resp, n)
		for i, got := range resp {
			assert.Equal(t, fmt.Sprintf("anc%d", i), got["id"])
			if i%2 == 0 {
				assert.Equal(t, "body", got["text"])
			} else {
				assert.Nil(t, got["text"])
				assert.Equal(t, true, got["isHidden"])
			}
		}
		assert.Equal(t, 1, follows.calls, "祖先%d件", n)
	}
}
