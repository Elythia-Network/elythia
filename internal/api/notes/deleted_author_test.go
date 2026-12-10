package notes

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// moderatorSet answers IsModerator from a fixed set of user IDs.
type moderatorSet map[string]bool

func (m moderatorSet) IsModerator(userID string) bool { return m[userID] }

// seedDeletedAuthorNote stores a public note whose author deleted their
// account and whose row was kept (#3207). The suspension flag is left unset
// on purpose so the tests fail if only the suspended-user filter hides it.
func seedDeletedAuthorNote(repo *testutil.MockNoteRepository, noteID string) *model.Note {
	n := seedPublicNote(repo, noteID)
	n.UserID = "gone"
	n.User.ID = "gone"
	n.User.IsDeleted = true
	return n
}

func TestShow_DeletedLocalAuthor(t *testing.T) {
	remote := "remote.example"
	for _, tt := range []struct {
		name     string
		viewer   *model.User
		host     *string
		wantCode int
	}{
		{"anonymous viewer", nil, nil, http.StatusBadRequest},
		{"signed-in viewer", &model.User{ID: "viewer"}, nil, http.StatusBadRequest},
		{"moderator", &model.User{ID: "mod"}, nil, http.StatusOK},
		{"deleted remote author is unaffected", nil, &remote, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			h.SetModeratorChecker(moderatorSet{"mod": true})
			n := seedDeletedAuthorNote(repo, "n1")
			n.User.Host = tt.host
			n.UserHost = tt.host

			c, rec := newJSONRequest(t, "/api/notes/show", `{"noteId":"n1"}`)
			if tt.viewer != nil {
				setAuthUser(c, tt.viewer)
			}
			require.NoError(t, h.Show(c))
			assert.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			if tt.wantCode == http.StatusBadRequest {
				assert.Contains(t, rec.Body.String(), "NO_SUCH_NOTE")
			}
		})
	}
}

// A suspended local user who did not delete their account keeps the upstream
// behaviour: the note is served to anyone who knows its ID.
func TestShow_SuspendedAuthorStillServed(t *testing.T) {
	h, repo := newTestHandler(t)
	n := seedPublicNote(repo, "n1")
	n.User.IsSuspended = true

	c, rec := newJSONRequest(t, "/api/notes/show", `{"noteId":"n1"}`)
	require.NoError(t, h.Show(c))
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestShowForVisitor_DeletedLocalAuthor(t *testing.T) {
	h, repo := newTestHandler(t)
	seedDeletedAuthorNote(repo, "n1")

	_, ok := h.ShowForVisitor(t.Context(), "n1")
	assert.False(t, ok, "the note page must not embed a deleted author's note")
}

func TestShow_HidesEmbedsOfDeletedLocalAuthor(t *testing.T) {
	for _, tt := range []struct {
		name       string
		viewer     *model.User
		wantHidden bool
	}{
		{"signed-in viewer", &model.User{ID: "viewer"}, true},
		{"moderator", &model.User{ID: "mod"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			h.SetModeratorChecker(moderatorSet{"mod": true})
			gone := seedDeletedAuthorNote(repo, "gone-note")
			text := "retained text"
			gone.Text = &text
			quote := seedPublicNote(repo, "quote")
			quoteText := "quoting"
			quote.Text = &quoteText
			quote.RenoteID = &gone.ID
			reply := seedPublicNote(repo, "reply")
			reply.ReplyID = &gone.ID

			for _, noteID := range []string{"quote", "reply"} {
				c, rec := newJSONRequest(t, "/api/notes/show", `{"noteId":"`+noteID+`"}`)
				setAuthUser(c, tt.viewer)
				require.NoError(t, h.Show(c))
				require.Equal(t, http.StatusOK, rec.Code, "the note of an active author stays visible")

				var resp map[string]any
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				key := "renote"
				if noteID == "reply" {
					key = "reply"
				}
				embed, ok := resp[key].(map[string]any)
				require.True(t, ok, "%s embed must be present", key)
				assert.Equal(t, tt.wantHidden, embed["isHidden"] == true, "%s isHidden", key)
				if tt.wantHidden {
					assert.Nil(t, embed["text"], "%s text must be blanked", key)
				}
			}
		})
	}
}

func TestBulkShow_DropsDeletedLocalAuthor(t *testing.T) {
	for _, tt := range []struct {
		name   string
		viewer *model.User
		want   []string
	}{
		{"signed-in viewer", &model.User{ID: "viewer"}, []string{"alive"}},
		{"moderator", &model.User{ID: "mod"}, []string{"alive", "gone"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			h.SetModeratorChecker(moderatorSet{"mod": true})
			seedPublicNote(repo, "alive")
			seedDeletedAuthorNote(repo, "gone")

			c, rec := newJSONRequest(t, "/api/notes", `{"noteIds":["alive","gone"]}`)
			setAuthUser(c, tt.viewer)
			require.NoError(t, h.BulkShow(c))
			require.Equal(t, http.StatusOK, rec.Code)
			assert.ElementsMatch(t, tt.want, responseIDs(t, rec.Body.Bytes()))
		})
	}
}

func TestShowPartialBulk_DropsDeletedLocalAuthor(t *testing.T) {
	h, repo := newTestHandler(t)
	seedPublicNote(repo, "alive")
	seedDeletedAuthorNote(repo, "gone")

	c, rec := newJSONRequest(t, "/api/notes/show-partial-bulk", `{"noteIds":["alive","gone"]}`)
	require.NoError(t, h.ShowPartialBulk(c))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"alive"}, responseIDs(t, rec.Body.Bytes()))
}

func TestRenotes_DropsDeletedLocalAuthor(t *testing.T) {
	for _, tt := range []struct {
		name   string
		viewer *model.User
		want   []string
	}{
		{"anonymous viewer", nil, []string{"r-alive"}},
		// 一覧は凍結した利用者と同じく、モデレーターにも出さない (#4385)。
		{"moderator", &model.User{ID: "mod"}, []string{"r-alive"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newQueryHandler(t)
			h.SetModeratorChecker(moderatorSet{"mod": true})
			parent := seedPublicNote(repo, "parent")
			alive := seedPublicNote(repo, "r-alive")
			alive.RenoteID = &parent.ID
			gone := seedDeletedAuthorNote(repo, "r-gone")
			gone.RenoteID = &parent.ID

			c, rec := newJSONRequest(t, "/api/notes/renotes", `{"noteId":"parent"}`)
			if tt.viewer != nil {
				setAuthUser(c, tt.viewer)
			}
			require.NoError(t, h.Renotes(c))
			require.Equal(t, http.StatusOK, rec.Code)
			assert.ElementsMatch(t, tt.want, responseIDs(t, rec.Body.Bytes()))
		})
	}
}

func TestConversation_HidesDeletedLocalAuthor(t *testing.T) {
	h, repo := newTestHandler(t)
	root := seedDeletedAuthorNote(repo, "root")
	text := "retained text"
	root.Text = &text
	child := seedPublicNote(repo, "child")
	child.ReplyID = &root.ID

	c, rec := newJSONRequest(t, "/api/notes/conversation", `{"noteId":"child"}`)
	require.NoError(t, h.Conversation(c))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1, "the ancestor keeps its place in the thread")
	assert.Equal(t, "root", resp[0]["id"])
	assert.Equal(t, true, resp[0]["isHidden"])
	assert.Nil(t, resp[0]["text"])
}

func TestTranslate_DeletedLocalAuthorIsInvisible(t *testing.T) {
	h, repo := newTestHandler(t)
	n := seedDeletedAuthorNote(repo, "n1")
	text := "retained text"
	n.Text = &text

	c, rec := newJSONRequest(t, "/api/notes/translate", `{"noteId":"n1","targetLang":"en"}`)
	setAuthUser(c, &model.User{ID: "viewer"})
	require.NoError(t, h.Translate(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "CANNOT_TRANSLATE_INVISIBLE_NOTE")
}

// Muting the thread of a note kept after its local author deleted their
// account answers as for a missing note, so the answer doesn't tell whether
// the note is still stored (#4385).
func TestThreadMutingCreate_DeletedLocalAuthor(t *testing.T) {
	h, noteRepo, _ := newThreadMuteHandler()
	noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "gone", User: &model.User{ID: "gone", IsDeleted: true}}
	rec := postDraft(h.ThreadMutingCreate, `{"noteId":"n1"}`, &model.User{ID: "u1"})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "5ff67ada-ed3b-2e71-8e87-a1a421e177d2")
}

// Favoriting such a note answers NO_SUCH_NOTE for every viewer.
func TestFavoritesCreate_DeletedLocalAuthor(t *testing.T) {
	h, noteRepo, favRepo := newExtraHandler(t)
	noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "gone", Visibility: model.NoteVisibilityPublic, User: &model.User{ID: "gone", IsDeleted: true}}
	rec := postExtra(h.FavoritesCreate, `{"noteId":"n1"}`, &model.User{ID: "u1"})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "6dd26674-e060-4816-909a-45ba3f4da458")
	assert.Empty(t, favRepo.Favorites)
}

// An ancestor's embedded reply target is blanked when its author is a local
// user who deleted their account, as notes/show does (#4385). A deleted user A
// is replied to by B, and B by C; asking for C's conversation must not carry
// A's text inside B's reply.
func TestConversation_HidesEmbedOfDeletedLocalAuthor(t *testing.T) {
	for _, tt := range []struct {
		name       string
		viewer     *model.User
		wantHidden bool
	}{
		{"anonymous", nil, true},
		{"moderator", &model.User{ID: "mod"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			h.SetModeratorChecker(moderatorSet{"mod": true})
			a := seedDeletedAuthorNote(repo, "a")
			text := "retained text"
			a.Text = &text
			b := seedPublicNote(repo, "b")
			b.ReplyID = &a.ID
			b.Reply = a
			cNote := seedPublicNote(repo, "c")
			cNote.ReplyID = &b.ID
			cNote.Reply = b

			c, rec := newJSONRequest(t, "/api/notes/conversation", `{"noteId":"c"}`)
			if tt.viewer != nil {
				setAuthUser(c, tt.viewer)
			}
			require.NoError(t, h.Conversation(c))
			require.Equal(t, http.StatusOK, rec.Code)
			var resp []map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			var bResp map[string]any
			for _, n := range resp {
				if n["id"] == "b" {
					bResp = n
				}
			}
			require.NotNil(t, bResp, "the active ancestor is listed")
			embed, ok := bResp["reply"].(map[string]any)
			require.True(t, ok, "the reply embed is present")
			assert.Equal(t, tt.wantHidden, embed["isHidden"] == true)
			assert.Equal(t, !tt.wantHidden, strings.Contains(rec.Body.String(), "retained text"))
		})
	}
}

// Starting the conversation from a deleted local author's note answers as for
// a missing note, except to moderators.
func TestConversation_DeletedLocalAuthorStartIsNotFound(t *testing.T) {
	h, repo := newTestHandler(t)
	h.SetModeratorChecker(moderatorSet{"mod": true})
	parent := seedPublicNote(repo, "parent")
	gone := seedDeletedAuthorNote(repo, "gone")
	gone.ReplyID = &parent.ID

	c, rec := newJSONRequest(t, "/api/notes/conversation", `{"noteId":"gone"}`)
	require.NoError(t, h.Conversation(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "e1035875-9551-45ec-afa8-1ded1fcb53c8")

	c, rec = newJSONRequest(t, "/api/notes/conversation", `{"noteId":"gone"}`)
	setAuthUser(c, &model.User{ID: "mod"})
	require.NoError(t, h.Conversation(c))
	assert.Equal(t, http.StatusOK, rec.Code)
}
