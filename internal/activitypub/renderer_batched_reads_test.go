package activitypub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// bulkMentions counts the lookups made one by one and in bulk.
type bulkMentions struct {
	single, bulk int
	err          error
}

func (b *bulkMentions) ResolveMention(userID string) (string, string, error) {
	b.single++
	return "@" + userID, "https://remote.example/users/" + userID, nil
}

func (b *bulkMentions) WithUsers([]string) (MentionResolver, error) {
	b.bulk++
	if b.err != nil {
		return nil, b.err
	}
	return &bulkMentions{}, nil
}

func directNote(t *testing.T, mentions, recipients []string) *model.Note {
	t.Helper()
	text := "hi"
	return &model.Note{ID: newIDGen(t).Generate(time.Now()), UserID: "author", Text: &text,
		Visibility: model.NoteVisibilitySpecified, Mentions: mentions, VisibleUserIDs: recipients}
}

// The recipients and the mentions of a direct note are read once (#4585).
func TestRenderNote_ReadsEachUserOnce(t *testing.T) {
	r, users := newRenderer(), &bulkMentions{}
	r.SetMentionResolver(users)

	out := mustRenderNote(t, r, directNote(t, []string{"a", "b"}, []string{"a", "b", "c"}), newIDGen(t))
	assert.Equal(t, []string{"https://remote.example/users/a", "https://remote.example/users/b", "https://remote.example/users/c"}, []string(out.To))
	assert.Len(t, out.Tag, 2)
	assert.Equal(t, []int{3, 0}, []int{users.single, users.bulk}, "a few users are looked up one by one")

	*users = bulkMentions{}
	out = mustRenderNote(t, r, directNote(t, []string{"a", "b"}, []string{"a", "b", "c", "d"}), newIDGen(t))
	assert.Len(t, out.To, 4)
	assert.Len(t, out.Tag, 2)
	assert.Equal(t, []int{0, 1}, []int{users.single, users.bulk})

	users.err = assert.AnError
	_, err := r.RenderNote(directNote(t, nil, []string{"a", "b", "c", "d"}), newIDGen(t))
	require.ErrorIs(t, err, assert.AnError)
}

// WithLoadedRelations uses the relations loaded with the note, and only when
// they belong to it.
func TestRenderer_WithLoadedRelations(t *testing.T) {
	r := newRenderer()
	down := failingResolver{err: assert.AnError}
	r.SetNoteResolver(down)
	r.SetPollResolver(down)
	reply, quoted, text := "r1", "q1", "hi"
	uri := "https://remote.example/notes/q1"
	idGen := newIDGen(t)
	note := func() *model.Note {
		n := &model.Note{ID: idGen.Generate(time.Now()), UserID: "author", Text: &text, Visibility: model.NoteVisibilityPublic,
			ReplyID: &reply, Reply: &model.Note{ID: reply}, RenoteID: &quoted, Renote: &model.Note{ID: quoted, URI: &uri}, HasPoll: true}
		n.Poll = &model.Poll{NoteID: n.ID, Choices: model.StringArray{"x"}}
		return n
	}

	out := mustRenderNote(t, r.WithLoadedRelations(), note(), idGen)
	assert.Equal(t, r.urls.NoteURI(reply), string(out.InReplyTo))
	assert.Equal(t, uri, string(out.MisskeyQuote))
	assert.Equal(t, "Question", string(out.Type))

	for name, breakIt := range map[string]func(*model.Note){
		"reply":  func(n *model.Note) { n.Reply.ID = "other" },
		"renote": func(n *model.Note) { n.Renote.ID = "other" },
		"poll":   func(n *model.Note) { n.Poll.NoteID = "other" },
	} {
		n := note()
		breakIt(n)
		_, err := r.WithLoadedRelations().RenderNote(n, idGen)
		require.ErrorIs(t, err, assert.AnError, name)
	}
	// 元の renderer は、今までどおり引く。
	for name, only := range map[string]func(*model.Note){
		"reply":  func(n *model.Note) { n.RenoteID, n.HasPoll = nil, false },
		"renote": func(n *model.Note) { n.ReplyID, n.HasPoll = nil, false },
		"poll":   func(n *model.Note) { n.ReplyID, n.RenoteID = nil, nil },
	} {
		n := note()
		only(n)
		_, err := r.RenderNote(n, idGen)
		require.ErrorIs(t, err, assert.AnError, name)
	}
}
