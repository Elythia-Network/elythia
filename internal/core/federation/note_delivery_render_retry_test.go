package federation_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// flakyFiles fails the first `failures` reads and runs onRead on each.
type flakyFiles struct {
	failures int
	reads    int
	onRead   func()
}

func (f *flakyFiles) FindByIDs([]string) ([]*model.DriveFile, error) {
	f.reads++
	if f.onRead != nil {
		f.onRead()
	}
	if f.reads <= f.failures {
		return nil, assert.AnError
	}
	return []*model.DriveFile{{ID: "f1", Type: "image/png", URL: "https://example.com/files/f1"}}, nil
}

// laggingNoteRepo answers FindByIDWithRelations from a replica that still has
// the row before the edit; the primary reads see the stored row.
type laggingNoteRepo struct {
	*testutil.MockNoteRepository
	stale *model.Note
}

func (r *laggingNoteRepo) FindByIDWithRelations(string) (*model.Note, error) {
	return r.stale, nil
}

// While a note cannot be rendered in full it is not delivered: the hook tries
// again, and gives up without sending an incomplete note.
func TestNoteDeliveryHook_RetriesFailedRendering(t *testing.T) {
	deliveries := map[string]func(*federation.NoteDeliveryHook, *model.Note, *model.User){
		"create": func(h *federation.NoteDeliveryHook, n *model.Note, a *model.User) { h.OnNoteCreated(n, a) },
		"edit": func(h *federation.NoteDeliveryHook, n *model.Note, a *model.User) {
			h.OnNoteEdited(n, a, corenote.EditedFrom{Visibility: n.Visibility, Mentions: n.Mentions})
		},
	}
	tests := []struct {
		name     string
		failures int
		deleted  bool
		// edited replaces the stored row while the hook waits.
		edited bool
		// readErr fails the read of the current row.
		readErr error
		// want is the number of deliveries; the edited case checks the inboxes.
		want int
	}{
		{name: "recovers", failures: 2, want: 1},
		{name: "keeps failing", failures: 3, want: 0},
		{name: "deleted while waiting", failures: 1, deleted: true, want: 0},
		{name: "edited while waiting", failures: 1, edited: true},
		{name: "current row unreadable", failures: 1, readErr: assert.AnError, want: 0},
	}
	for kind, deliver := range deliveries {
		for _, tt := range tests {
			t.Run(kind+"/"+tt.name, func(t *testing.T) {
				enq := &stubEnqueuer{}
				userRepo := testutil.NewMockUserRepository()
				followingRepo := testutil.NewMockFollowingRepository()
				keypairRepo := testutil.NewMockUserKeypairRepository()
				noteRepo := testutil.NewMockNoteRepository()
				noteRepo.FindErr = tt.readErr
				notes := &laggingNoteRepo{MockNoteRepository: noteRepo}
				urls := activitypub.NewURLBuilder("https://example.com")
				renderer := activitypub.NewRenderer(urls)
				idGen, err := id.NewGenerator("aidx")
				require.NoError(t, err)
				hook := federation.NewNoteDeliveryHook(federation.NewDeliverService(enq, userRepo, followingRepo, keypairRepo, urls, nil),
					renderer, urls, idGen, userRepo, notes, nil)
				hook.SetRenderRetryDelays(time.Millisecond, time.Millisecond)

				author := makeLocalAuthor(t, userRepo, keypairRepo)
				followingRepo.RemoteInboxes[author.ID] = []string{"https://r.example/inbox"}
				text := "photo"
				note := makeNote(author.ID, model.NoteVisibilityPublic)
				note.Text, note.FileIDs = &text, model.StringArray{"f1"}
				noteRepo.Notes[note.ID], notes.stale = note, note
				files := &flakyFiles{failures: tt.failures}
				if tt.deleted {
					files.onRead = func() { delete(noteRepo.Notes, note.ID) }
				}
				if tt.edited {
					for _, name := range []string{"carol", "dave"} {
						host := name + ".example"
						inbox := "https://" + host + "/inbox"
						userRepo.Users[name] = &model.User{ID: name, Username: name, Host: &host, Inbox: &inbox}
					}
					note.Mentions = model.StringArray{"carol"}
					// 編集は新しい行を書き、手元のnoteは変えない。
					files.onRead = func() {
						after, at := *note, time.Now()
						newText := "edited"
						after.Text, after.UpdatedAt = &newText, &at
						after.Mentions = model.StringArray{"dave"}
						noteRepo.Notes[note.ID] = &after
					}
				}
				renderer.SetFileResolver(files)

				deliver(hook, note, author)
				if tt.edited {
					// 宛先も編集後の行で決まる。編集の配送は、外した相手にも届ける。
					want := []string{"https://r.example/inbox", "https://dave.example/inbox"}
					if kind == "edit" {
						want = append(want, "https://carol.example/inbox")
					}
					var got []string
					for _, c := range enq.calls {
						got = append(got, c.Inbox)
					}
					assert.ElementsMatch(t, want, got)
				} else {
					require.Len(t, enq.calls, tt.want)
				}
				for _, c := range enq.calls {
					assert.Contains(t, string(c.Body), "https://example.com/files/f1")
					if tt.edited {
						assert.Contains(t, string(c.Body), "edited")
						assert.NotContains(t, string(c.Body), "photo")
					} else {
						assert.Contains(t, string(c.Body), "photo")
					}
				}
			})
		}
	}
}

// The QuoteRequest embeds the quoting note, so it is not sent incomplete either.
func TestNoteDeliveryHook_SendQuoteRequest_FailedRendering(t *testing.T) {
	enq := &stubEnqueuer{}
	userRepo := testutil.NewMockUserRepository()
	urls := activitypub.NewURLBuilder("https://example.com")
	renderer := activitypub.NewRenderer(urls)
	renderer.SetFileResolver(&flakyFiles{failures: 1})
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	hook := federation.NewNoteDeliveryHook(federation.NewDeliverService(enq, userRepo, testutil.NewMockFollowingRepository(), testutil.NewMockUserKeypairRepository(), urls, nil),
		renderer, urls, idGen, userRepo, testutil.NewMockNoteRepository(), nil)
	host, inbox := "remote.example", "https://remote.example/inbox"
	note := makeNote("alice", model.NoteVisibilityPublic)
	note.FileIDs = model.StringArray{"f1"}
	err = hook.SendQuoteRequest(note, "https://remote.example/notes/1", &model.User{ID: "bob", Host: &host, Inbox: &inbox})
	require.ErrorIs(t, err, assert.AnError)
	assert.Empty(t, enq.calls)
}
