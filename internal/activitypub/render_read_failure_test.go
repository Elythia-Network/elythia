package activitypub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

func mustRenderNote(t testing.TB, r *Renderer, n *model.Note, idGen id.Generator) *Note {
	t.Helper()
	out, err := r.RenderNote(n, idGen)
	require.NoError(t, err)
	return out
}

func mustRenderCreate(t testing.TB, r *Renderer, n *model.Note, idGen id.Generator) *Create {
	t.Helper()
	out, err := r.RenderCreate(n, idGen)
	require.NoError(t, err)
	return out
}

// failingResolver answers every lookup of the renderer with err.
type failingResolver struct{ err error }

func (f failingResolver) ResolveMention(string) (string, string, error)           { return "", "", f.err }
func (f failingResolver) FindByIDs([]string) ([]*model.DriveFile, error)          { return nil, f.err }
func (f failingResolver) FindByID(string) (*model.Note, error)                    { return nil, f.err }
func (f failingResolver) FindByNoteID(string) (*model.Poll, error)                { return nil, f.err }
func (f failingResolver) FindByNameAndHost(string, *string) (*model.Emoji, error) { return nil, f.err }
func (f failingResolver) FindManyByNamesAndHost([]string, *string) ([]*model.Emoji, error) {
	return nil, f.err
}

func (f failingResolver) FindManyByKeys([]model.EmojiKey) ([]*model.Emoji, error) {
	return nil, f.err
}

// A read that fails while a note is rendered fails the rendering. The peer
// would otherwise store the incomplete note as the real one.
func TestRenderNote_FailedReadIsAnError(t *testing.T) {
	idGen := newIDGen(t)
	other, text := "other", "hi"
	base := func() *model.Note {
		return &model.Note{ID: idGen.Generate(time.Now()), UserID: "author", Text: &text, Visibility: model.NoteVisibilityPublic}
	}
	down := failingResolver{err: assert.AnError}
	tests := []struct {
		name string
		wire func(*Renderer)
		note func(*model.Note)
	}{
		{"attachments", func(r *Renderer) { r.SetFileResolver(down) }, func(n *model.Note) { n.FileIDs = model.StringArray{"f1"} }},
		{"reply target", func(r *Renderer) { r.SetNoteResolver(down) }, func(n *model.Note) { n.ReplyID = &other }},
		{"quoted note", func(r *Renderer) { r.SetNoteResolver(down) }, func(n *model.Note) { n.RenoteID = &other }},
		{"mention", func(r *Renderer) { r.SetMentionResolver(down) }, func(n *model.Note) { n.Mentions = model.StringArray{"u"} }},
		{"recipient", func(r *Renderer) { r.SetMentionResolver(down) }, func(n *model.Note) {
			n.Visibility, n.VisibleUserIDs = model.NoteVisibilitySpecified, model.StringArray{"u"}
		}},
		{"emojis", func(r *Renderer) { r.SetEmojiResolver(down) }, func(n *model.Note) { n.Emojis = model.StringArray{"e"} }},
		{"poll", func(r *Renderer) { r.SetPollResolver(down) }, func(n *model.Note) { n.HasPoll = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRenderer()
			tt.wire(r)
			n := base()
			tt.note(n)
			_, err := r.RenderNote(n, idGen)
			require.ErrorIs(t, err, assert.AnError)
			_, err = r.RenderCreate(n, idGen)
			require.ErrorIs(t, err, assert.AnError)
			_, err = r.RenderNoteUpdate(n, idGen)
			require.ErrorIs(t, err, assert.AnError)
			_, err = r.RenderQuoteRequest(n, "https://remote.example/notes/9", idGen)
			require.ErrorIs(t, err, assert.AnError)
		})
	}
}

// A row that is gone is not a failure: its field is left out, and no local URL
// is made up for a note that no longer exists.
func TestRenderNote_MissingRowsAreLeftOut(t *testing.T) {
	r := newRenderer()
	gone := failingResolver{err: gorm.ErrRecordNotFound}
	r.SetNoteResolver(gone)
	r.SetPollResolver(gone)
	r.SetMentionResolver(failingResolver{err: ErrMentionUserNotFound})
	idGen := newIDGen(t)
	reply, quoted, text := "gone1", "gone2", "hi"
	out := mustRenderNote(t, r, &model.Note{
		ID: idGen.Generate(time.Now()), UserID: "author", Text: &text, Visibility: model.NoteVisibilityPublic,
		ReplyID: &reply, RenoteID: &quoted, HasPoll: true, Mentions: model.StringArray{"u"},
	}, idGen)
	assert.Empty(t, out.InReplyTo)
	assert.Empty(t, out.MisskeyQuote)
	assert.Empty(t, out.QuoteURL)
	assert.NotContains(t, out.Content, "quote-inline")
	assert.Equal(t, "Note", string(out.Type))
	assert.Empty(t, out.Tag)
}

// The actor and the reaction are still sent without their emoji: they are
// rendered again on the next fetch or change.
func TestRenderPersonAndLike_FailedEmojiReadIsNotFatal(t *testing.T) {
	r := newRenderer()
	r.SetEmojiResolver(failingResolver{err: assert.AnError})
	u := &model.User{ID: "u1", Username: "alice", Emojis: model.StringArray{"e"}}
	assert.Empty(t, r.RenderPerson(u, nil, "PEM", nil).Tag)
	assert.Empty(t, r.RenderLike(u, "https://remote.example/notes/1", ":e:", "https://example.com/likes/1").Tag)
}

// laggingNotes has no row on the replica; primary answers for the primary.
type laggingNotes struct {
	failingResolver
	primary func(id string) (*model.Note, error)
}

func (l laggingNotes) FindByIDWithUserOnPrimary(id string) (*model.Note, error) {
	return l.primary(id)
}

// A reply target or a quoted note that the replica does not have yet is read
// from the primary before it is taken for gone.
func TestRenderNote_ReplicaLagIsNotAMissingNote(t *testing.T) {
	remoteURI := "https://remote.example/notes/9"
	idGen := newIDGen(t)
	reply, quoted, text := "local1", "remote1", "hi"
	n := &model.Note{ID: idGen.Generate(time.Now()), UserID: "author", Text: &text, Visibility: model.NoteVisibilityPublic,
		ReplyID: &reply, RenoteID: &quoted}
	render := func(primary func(string) (*model.Note, error)) (*Note, error) {
		r := newRenderer()
		r.SetNoteResolver(laggingNotes{failingResolver{err: gorm.ErrRecordNotFound}, primary})
		return r.RenderNote(n, idGen)
	}

	out, err := render(func(id string) (*model.Note, error) {
		if id == quoted {
			return &model.Note{ID: id, URI: &remoteURI}, nil
		}
		return &model.Note{ID: id}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, newRenderer().urls.NoteURI(reply), out.InReplyTo.String())
	assert.Equal(t, remoteURI, out.QuoteURL.String())

	out, err = render(func(string) (*model.Note, error) { return nil, gorm.ErrRecordNotFound })
	require.NoError(t, err)
	assert.Empty(t, out.InReplyTo)
	assert.Empty(t, out.QuoteURL)

	_, err = render(func(string) (*model.Note, error) { return nil, assert.AnError })
	require.ErrorIs(t, err, assert.AnError)
}
