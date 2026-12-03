package federation_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/plugin"
)

// #4320: an edit goes out as an Update carrying `updated` to the recipients of
// the Create: followers, specified recipients, mentioned remote users and, for
// a public note, the relay.
func TestNoteDeliveryHook_OnNoteEdited(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, _ := newNoteDeliveryHook(t)
	author := makeLocalAuthor(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes[author.ID] = []string{"https://r.example/inbox"}
	host, inbox := "remote.example", "https://remote.example/users/bob/inbox"
	userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob", Host: &host, Inbox: &inbox}
	relay := &fakeRelayBroadcaster{}
	hook.SetRelayBroadcaster(relay)
	edited := time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC)
	text := "edited"

	for _, tc := range []struct {
		vis   model.NoteVisibility
		want  []string
		relay bool
	}{
		{model.NoteVisibilityPublic, []string{"https://r.example/inbox", inbox}, true},
		{model.NoteVisibilityHome, []string{"https://r.example/inbox", inbox}, false},
		{model.NoteVisibilityFollowers, []string{"https://r.example/inbox", inbox}, false},
		{model.NoteVisibilitySpecified, []string{inbox}, false},
	} {
		enq.calls, relay.calls = nil, nil
		note := makeNote(author.ID, tc.vis)
		note.Text, note.UpdatedAt, note.Mentions = &text, &edited, model.StringArray{"bob"}
		if tc.vis == model.NoteVisibilitySpecified {
			note.VisibleUserIDs = model.StringArray{"bob"}
		}
		hook.OnNoteEdited(note, author, corenote.EditedFrom{Visibility: tc.vis})
		var inboxes []string
		for _, c := range enq.calls {
			inboxes = append(inboxes, c.Inbox)
			var got map[string]any
			require.NoError(t, json.Unmarshal(c.Body, &got))
			assert.Equal(t, "Update", got["type"])
			assert.Equal(t, "2026-12-03T01:02:03.000Z", got["object"].(map[string]any)["updated"], "編集日時を載せる")
		}
		assert.ElementsMatch(t, tc.want, inboxes, tc.vis)
		if tc.relay {
			require.Len(t, relay.calls, 1)
			assert.IsType(t, &activitypub.Update{}, relay.calls[0].Activity)
		} else {
			assert.Empty(t, relay.calls, tc.vis)
		}
	}

	// ローカル限定のノートと、リモートの作者のノートは配らない。
	enq.calls = nil
	lonly := makeNote(author.ID, model.NoteVisibilityPublic)
	lonly.Text, lonly.LocalOnly = &text, true
	hook.OnNoteEdited(lonly, author, corenote.EditedFrom{})
	hook.OnNoteEdited(makeNote("bob", model.NoteVisibilityPublic), userRepo.Users["bob"], corenote.EditedFrom{})
	assert.Empty(t, enq.calls)
}

// #4320: the edit also reaches a user the edit removed from the mentions
// (who got the Create but is not a follower), and the relay when the edit
// demoted a public note.
func TestNoteDeliveryHook_OnNoteEdited_ReachesEarlierRecipients(t *testing.T) {
	hook, enq, userRepo, _, keypairRepo, _ := newNoteDeliveryHook(t)
	author := makeLocalAuthor(t, userRepo, keypairRepo)
	host, inbox := "remote.example", "https://remote.example/users/bob/inbox"
	userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob", Host: &host, Inbox: &inbox}
	relay := &fakeRelayBroadcaster{}
	hook.SetRelayBroadcaster(relay)
	text := "redacted"

	note := makeNote(author.ID, model.NoteVisibilityHome)
	note.Text = &text
	hook.OnNoteEdited(note, author, corenote.EditedFrom{Mentions: []string{"bob"}, Visibility: model.NoteVisibilityPublic})
	assert.Equal(t, []string{inbox}, enqueuedInboxes(enq), "外したメンション先にも届ける")
	require.Len(t, relay.calls, 1, "public から下げた編集は relay にも届ける")
}

// #4320: the plugin delivery restrictions (#4199) apply to the edit as to the
// Create.
func TestNoteDeliveryHook_Rules_OnNoteEdited(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo, rules := newRuledNoteDeliveryHook(t)
	author := makeLocalAuthor(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes[author.ID] = []string{"https://a.example/inbox", "https://b.example/inbox"}
	relay := &fakeRelayBroadcaster{}
	hook.SetRelayBroadcaster(relay)

	note := makeNote(author.ID, model.NoteVisibilityPublic)
	text := "edited"
	note.Text = &text
	noteRepo.Notes[note.ID] = note
	rules.set(map[string]plugin.DeliveryTargets{
		note.ID: {Mode: plugin.DeliveryTargetsInclude, Hosts: []string{"a.example"}},
	}, false)

	hook.OnNoteEdited(note, author, corenote.EditedFrom{Visibility: model.NoteVisibilityPublic})
	assert.Equal(t, []string{"https://a.example/inbox"}, enqueuedInboxes(enq))
	assert.Empty(t, relay.calls)
}
