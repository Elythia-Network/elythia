package notesfilter_test

import (
	"errors"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

type followSet struct {
	follows map[string]bool
	err     error
}

func (f followSet) Exists(followerID, followeeID string) (bool, error) {
	return f.follows[followerID+">"+followeeID], f.err
}

// Mirrors upstream NotificationService.isNoteHardMuted (#4612).
func TestNotificationHardMute(t *testing.T) {
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	zero := 0
	note := func(author, text string, mod func(*model.Note)) *model.Note {
		n := mkNote(author, text, "")
		n.ID = gen.Generate(time.Now().Add(-time.Hour))
		n.Visibility = model.NoteVisibilityPublic
		n.User = &model.User{ID: author}
		if mod != nil {
			mod(n)
		}
		return n
	}
	renoteOf := func(target *model.Note) func(*model.Note) {
		return func(n *model.Note) { n.RenoteID, n.Renote = &target.ID, target }
	}
	replyTo := func(target *model.Note) func(*model.Note) {
		return func(n *model.Note) { n.ReplyID, n.Reply = &target.ID, target }
	}
	followersOnly := func(n *model.Note) { n.Visibility = model.NoteVisibilityFollowers }
	follow := followSet{follows: map[string]bool{"me>bob": true}}

	for name, tc := range map[string]struct {
		note    *model.Note
		follows followSet
		want    bool
	}{
		"text":                 {note("bob", "a spoiler", nil), follow, true},
		"no match":             {note("bob", "hello", nil), follow, false},
		"reply target":         {note("bob", "hi", replyTo(note("carol", "spoiler", nil))), follow, true},
		"quote target":         {note("bob", "hi", renoteOf(note("carol", "spoiler", nil))), follow, true},
		"pure renote":          {note("bob", "", renoteOf(note("carol", "spoiler", nil))), follow, true},
		"pure renote of mine":  {note("bob", "", renoteOf(note("me", "x", replyTo(note("carol", "spoiler", nil))))), follow, false},
		"own note":             {note("me", "spoiler", nil), follow, false},
		"own note with quote":  {note("me", "hi", renoteOf(note("carol", "spoiler", nil))), follow, false},
		"followers, following": {note("bob", "spoiler", followersOnly), follow, true},
		"followers, not":       {note("bob", "spoiler", followersOnly), followSet{}, false},
		"followers, error":     {note("bob", "spoiler", followersOnly), followSet{follows: follow.follows, err: errors.New("x")}, false},
		"followers, mentioned": {note("bob", "spoiler", func(n *model.Note) { followersOnly(n); n.Mentions = []string{"me"} }), followSet{}, true},
		"followers, reply to me": {note("bob", "spoiler", func(n *model.Note) {
			followersOnly(n)
			replyTo(note("me", "x", nil))(n)
		}), followSet{}, true},
		"specified to others": {note("bob", "spoiler", func(n *model.Note) { n.Visibility = model.NoteVisibilitySpecified }), follow, false},
		"hidden by time":      {note("bob", "spoiler", func(n *model.Note) { n.User.MakeNotesHiddenBefore = &zero }), follow, false},
		"followers by time":   {note("bob", "spoiler", func(n *model.Note) { n.User.MakeNotesFollowersOnlyBefore = &zero }), followSet{}, false},
		"quote of followers":  {note("bob", "hi", renoteOf(note("carol", "spoiler", followersOnly))), follow, false},
		"quote of followee":   {note("carol", "hi", renoteOf(note("bob", "spoiler", followersOnly))), follow, true},
	} {
		t.Run(name, func(t *testing.T) {
			profiles := testutil.NewMockUserRepository()
			profiles.Profiles["me"] = &model.UserProfile{UserID: "me", HardMutedWords: datatypes.JSON(`[["spoiler"]]`)}
			m := notesfilter.NewNotificationHardMute(profiles, tc.follows, gen)
			assert.Equal(t, tc.want, m.IsNoteHardMuted("me", func() (*model.Note, error) { return tc.note, nil }))
			assert.False(t, m.IsNoteHardMuted("me", func() (*model.Note, error) { return nil, errors.New("db down") }))
		})
	}
}

// The server evaluates the regexes that a list leaves to the frontend: nothing
// after the server hides a push notification (#4612).
func TestNotificationHardMute_Regexp(t *testing.T) {
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	n := mkNote("bob", "ネタバレ注意", "")
	n.ID = gen.Generate(time.Now().Add(-time.Hour))
	n.Visibility = model.NoteVisibilityPublic
	n.User = &model.User{ID: "bob"}
	for rule, want := range map[string]bool{
		"/ネタバレ/i": true, `/\\p{Katakana}+/u`: true, "/ネタバレ/v": true, "/注意報/i": false, "/(/": false, "ネタバレ": false,
	} {
		profiles := testutil.NewMockUserRepository()
		profiles.Profiles["me"] = &model.UserProfile{UserID: "me", HardMutedWords: datatypes.JSON(`["` + rule + `"]`)}
		m := notesfilter.NewNotificationHardMute(profiles, followSet{}, gen)
		assert.Equal(t, want, m.IsNoteHardMuted("me", func() (*model.Note, error) { return n, nil }), rule)
	}
}

// The note is not read for a recipient who mutes no word.
func TestNotificationHardMute_DoesNotLoadWithoutWords(t *testing.T) {
	profiles := testutil.NewMockUserRepository()
	profiles.Profiles["none"] = &model.UserProfile{UserID: "none"}
	profiles.Profiles["empty"] = &model.UserProfile{UserID: "empty", HardMutedWords: datatypes.JSON(`[]`)}
	m := notesfilter.NewNotificationHardMute(profiles, followSet{}, nil)
	for _, who := range []string{"none", "empty", "missing"} {
		assert.False(t, m.IsNoteHardMuted(who, func() (*model.Note, error) {
			t.Errorf("%s: loaded the note", who)
			return nil, nil
		}))
	}
}
