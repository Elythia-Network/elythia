package e2e_federation

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An edit on one Elythia reaches a follower's server as an Update (#4320):
// server B replaces the text and records the edit time it was sent.
func TestFederation_NoteEditReachesFollowers(t *testing.T) {
	resetDB(t, serverA)
	resetDB(t, serverB)

	alice := signup(t, serverA, "alice", nil)
	bob := signup(t, serverB, "bob", nil)
	followRemoteAndWait(t, serverB, serverA, bob, alice)

	created := srvAPICall(t, serverA, "notes/create", map[string]any{
		"i":    alice.Token,
		"text": "before the edit",
	})
	noteID := created["createdNote"].(map[string]any)["id"].(string)
	remote := resolveRemoteNote(t, serverB, noteURI(serverA, noteID), bob)
	remoteID := remote["id"].(string)
	require.Equal(t, "before the edit", remote["text"])
	_, edited := remote["updatedAt"]
	require.False(t, edited, "編集していないノートは updatedAt を持たない")

	updated := srvAPICall(t, serverA, "notes/update", map[string]any{
		"i":      alice.Token,
		"noteId": noteID,
		"text":   "after the edit",
	})
	editedAt := updated["updatedNote"].(map[string]any)["updatedAt"].(string)
	require.NotEmpty(t, editedAt)

	var got struct {
		Text      string `json:"text"`
		UpdatedAt string `json:"updatedAt"`
	}
	// 条件の関数は別の goroutine で動くので、その中で require を使わない。
	assert.Eventually(t, func() bool {
		resp := srvAPIPost(t, serverB, "notes/show", map[string]any{"i": bob.Token, "noteId": remoteID})
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&got) == nil && got.Text == "after the edit"
	}, 15*time.Second, 200*time.Millisecond, "the edit does not reach server B")
	assert.Equal(t, editedAt, got.UpdatedAt, "送り手の編集日時 (`updated`) を記録する")
}

// A poll note is federated as a Question, so its edit arrives as an
// Update(Question) (#4320). Server B applies the text, not only the votes.
func TestFederation_PollNoteEditReachesFollowers(t *testing.T) {
	resetDB(t, serverA)
	resetDB(t, serverB)

	alice := signup(t, serverA, "alice", nil)
	bob := signup(t, serverB, "bob", nil)
	followRemoteAndWait(t, serverB, serverA, bob, alice)

	created := srvAPICall(t, serverA, "notes/create", map[string]any{
		"i":    alice.Token,
		"text": "poll before",
		"poll": map[string]any{"choices": []string{"yes", "no"}},
	})
	noteID := created["createdNote"].(map[string]any)["id"].(string)
	remote := resolveRemoteNote(t, serverB, noteURI(serverA, noteID), bob)
	remoteID := remote["id"].(string)
	require.Equal(t, "poll before", remote["text"])

	srvAPICall(t, serverA, "notes/update", map[string]any{
		"i":      alice.Token,
		"noteId": noteID,
		"text":   "poll after",
	})
	assert.Eventually(t, func() bool {
		resp := srvAPIPost(t, serverB, "notes/show", map[string]any{"i": bob.Token, "noteId": remoteID})
		defer resp.Body.Close()
		var got struct {
			Text string `json:"text"`
		}
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&got) == nil && got.Text == "poll after"
	}, 15*time.Second, 200*time.Millisecond, "the edit of a poll note does not reach server B")
}
