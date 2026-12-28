package federation_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// flakyTargets fails the first `failures` reads of the renoted note and runs
// onRead on each.
type flakyTargets struct {
	*testutil.MockNoteRepository
	failures, reads int
	onRead          func()
}

func (r *flakyTargets) FindByID(id string) (*model.Note, error) {
	r.reads++
	if r.onRead != nil {
		r.onRead()
	}
	if r.reads <= r.failures {
		return nil, assert.AnError
	}
	return r.MockNoteRepository.FindByID(id)
}

// flakyAuthors fails the first `failures` reads of the user id.
type flakyAuthors struct {
	repository.UserRepository
	id              string
	failures, reads int
	onRead          func()
}

func (r *flakyAuthors) FindByID(id string) (*model.User, error) {
	if id != r.id {
		return r.UserRepository.FindByID(id)
	}
	r.reads++
	if r.onRead != nil {
		r.onRead()
	}
	if r.reads <= r.failures {
		return nil, assert.AnError
	}
	return r.UserRepository.FindByID(id)
}

// #4623: a renote is delivered although the first reads of the renoted note or
// of its author fail, and only once to each inbox.
func TestNoteDeliveryHook_RetriesAnnounceReads(t *testing.T) {
	const followers, renoted = "https://r.example/inbox", "https://origin.example/inbox"
	for _, tt := range []struct {
		name                          string
		targetFailures, userFailures  int
		targetMissing, userMissing    bool
		deleteOnTarget, deleteOnUser  bool
		want                          []string
		wantTargetReads, wantUserRead int
	}{
		{name: "no failure", want: []string{followers, renoted}, wantTargetReads: 1, wantUserRead: 1},
		{name: "target recovers", targetFailures: 2, want: []string{followers, renoted}, wantTargetReads: 3, wantUserRead: 1},
		{name: "target keeps failing", targetFailures: 3, wantTargetReads: 3},
		{name: "target is gone", targetMissing: true, wantTargetReads: 1},
		{name: "renote deleted while waiting for the target", targetFailures: 1, deleteOnTarget: true, wantTargetReads: 1},
		{name: "author recovers", userFailures: 2, want: []string{followers, renoted}, wantTargetReads: 1, wantUserRead: 3},
		{name: "author keeps failing", userFailures: 3, want: []string{followers}, wantTargetReads: 1, wantUserRead: 3},
		{name: "author is gone", userMissing: true, want: []string{followers}, wantTargetReads: 1, wantUserRead: 1},
		{name: "renote deleted while waiting for the author", userFailures: 1, deleteOnUser: true, want: []string{followers}, wantTargetReads: 1, wantUserRead: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			enq := &stubEnqueuer{}
			users := testutil.NewMockUserRepository()
			followings := testutil.NewMockFollowingRepository()
			keypairs := testutil.NewMockUserKeypairRepository()
			stored := testutil.NewMockNoteRepository()
			notes := &flakyTargets{MockNoteRepository: stored, failures: tt.targetFailures}
			authors := &flakyAuthors{UserRepository: users, id: "bob", failures: tt.userFailures}
			urls := activitypub.NewURLBuilder("https://example.com")
			idGen, err := id.NewGenerator("aidx")
			require.NoError(t, err)
			hook := federation.NewNoteDeliveryHook(federation.NewDeliverService(enq, users, followings, keypairs, urls, nil),
				activitypub.NewRenderer(urls), urls, idGen, authors, notes, nil)
			hook.SetRenderRetryDelays(time.Millisecond, time.Millisecond)

			author := makeLocalAuthor(t, users, keypairs)
			followings.RemoteInboxes[author.ID] = []string{followers}
			host, inbox := "origin.example", renoted
			if !tt.userMissing {
				users.Users["bob"] = &model.User{ID: "bob", Username: "bob", Host: &host, Inbox: &inbox}
			}
			if !tt.targetMissing {
				stored.Notes["target"] = &model.Note{ID: "target", UserID: "bob", UserHost: &host, Visibility: model.NoteVisibilityPublic}
			}
			target := "target"
			renote := makeNote(author.ID, model.NoteVisibilityPublic)
			renote.RenoteID = &target
			stored.Notes[renote.ID] = renote
			if tt.deleteOnTarget {
				notes.onRead = func() { delete(stored.Notes, renote.ID) }
			}
			if tt.deleteOnUser {
				authors.onRead = func() { delete(stored.Notes, renote.ID) }
			}

			hook.OnNoteCreated(renote, author)

			var got []string
			for _, c := range enq.calls {
				got = append(got, c.Inbox)
			}
			assert.ElementsMatch(t, tt.want, got)
			assert.Equal(t, tt.wantTargetReads, notes.reads)
			assert.Equal(t, tt.wantUserRead, authors.reads)
		})
	}
}

// #4623: a renoted note missing on the replica is read on the primary, and one
// deleted since the renote was read is not announced.
func TestNoteDeliveryHook_AnnounceReadsTheRenotedNoteAgain(t *testing.T) {
	target := &model.Note{ID: "target", UserID: "bob", Visibility: model.NoteVisibilityPublic}
	for name, tt := range map[string]struct {
		onPrimary bool
		want      int
	}{
		"only on the primary": {true, 1},
		"deleted meanwhile":   {false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			enq := &stubEnqueuer{}
			users := testutil.NewMockUserRepository()
			followings := testutil.NewMockFollowingRepository()
			keypairs := testutil.NewMockUserKeypairRepository()
			notes := staleReplica{testutil.NewMockNoteRepository()}
			if tt.onPrimary {
				notes.Notes["target"] = target
			}
			urls := activitypub.NewURLBuilder("https://example.com")
			idGen, err := id.NewGenerator("aidx")
			require.NoError(t, err)
			hook := federation.NewNoteDeliveryHook(federation.NewDeliverService(enq, users, followings, keypairs, urls, nil),
				activitypub.NewRenderer(urls), urls, idGen, users, notes, nil)
			author := makeLocalAuthor(t, users, keypairs)
			followings.RemoteInboxes[author.ID] = []string{"https://r.example/inbox"}
			renoteID := "target"
			renote := makeNote(author.ID, model.NoteVisibilityPublic)
			renote.RenoteID, renote.Renote = &renoteID, target

			hook.OnNoteCreated(renote, author)
			assert.Len(t, enq.calls, tt.want)
		})
	}
}

// staleReplica has no note on the replica that FindByID reads.
type staleReplica struct {
	*testutil.MockNoteRepository
}

func (staleReplica) FindByID(string) (*model.Note, error) { return nil, repository.ErrNotFound }
