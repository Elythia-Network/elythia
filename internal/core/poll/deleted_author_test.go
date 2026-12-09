package poll

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// A poll kept after its local author deleted their account ends without a
// notification to anyone, and is marked so the next tick skips it (#4385).
func TestExpiryWorker_SkipsDeletedLocalAuthor(t *testing.T) {
	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	w, pollRepo, voteRepo, noteRepo, userRepo, notif := newWorkerSetup(t, now)
	userRepo.Users["alice"] = &model.User{ID: "alice", IsDeleted: true}
	seedLocalUser(userRepo, "bob")
	seedExpiredPoll(t, pollRepo, noteRepo, "n1", "alice", now.Add(-time.Minute))
	require.NoError(t, voteRepo.Create(&model.PollVote{ID: "v1", NoteID: "n1", UserID: "bob", Choice: 0}))

	require.NoError(t, w.Tick(context.Background()))

	assert.Empty(t, notif.snapshot(), "neither the author nor the voters are notified")
	require.NotNil(t, pollRepo.Polls["n1"].NotifiedAt, "the poll is marked as notified")
}

// A failed author lookup does not drop the notifications.
func TestExpiryWorker_AuthorLookupFailureStillNotifies(t *testing.T) {
	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	w, pollRepo, voteRepo, noteRepo, userRepo, notif := newWorkerSetup(t, now)
	seedLocalUser(userRepo, "bob")
	seedExpiredPoll(t, pollRepo, noteRepo, "n1", "ghost", now.Add(-time.Minute))
	require.NoError(t, voteRepo.Create(&model.PollVote{ID: "v1", NoteID: "n1", UserID: "bob", Choice: 0}))

	require.NoError(t, w.Tick(context.Background()))

	require.Len(t, notif.snapshot(), 1)
	assert.Equal(t, "bob", notif.snapshot()[0].NotifieeID)
}

func TestExpiryWorker_AuthorDeletedLocallyWithoutUserRepo(t *testing.T) {
	w := NewExpiryWorker(testutil.NewMockPollRepository(), nil, nil, nil, nil, time.Minute, 10)
	assert.False(t, w.authorDeletedLocally("alice"))
}

// Voting on a poll kept after its local author deleted their account answers
// as for a missing note (#4385).
func TestVote_DeletedLocalAuthorIsNotFound(t *testing.T) {
	noteRepo := testutil.NewMockNoteRepository()
	pollRepo := testutil.NewMockPollRepository()
	svc := NewService(noteRepo, pollRepo, testutil.NewMockPollVoteRepository(), nil, nil, nil)
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "gone", Visibility: model.NoteVisibilityPublic, HasPoll: true,
		User: &model.User{ID: "gone", IsDeleted: true},
	}
	pollRepo.Polls["n1"] = &model.Poll{NoteID: "n1", Choices: model.StringArray{"A"}, Votes: model.Int64Array{0}}

	err := svc.Vote(&model.User{ID: "viewer"}, "n1", 0)
	require.ErrorIs(t, err, ErrNoteNotFound)
}
