package poll

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingPollUsers / countingPollNotes count the reads of one tick.
type countingPollUsers struct {
	*testutil.MockUserRepository
	calls    int
	batchErr error
}

func (r *countingPollUsers) FindByID(id string) (*model.User, error) {
	r.calls++
	return r.MockUserRepository.FindByID(id)
}

func (r *countingPollUsers) FindManyByIDs(ids []string) ([]*model.User, error) {
	r.calls++
	if r.batchErr != nil {
		return nil, r.batchErr
	}
	return r.MockUserRepository.FindManyByIDs(ids)
}

type countingPollNotes struct {
	*testutil.MockNoteRepository
	calls        int
	relationsErr error
}

func (r *countingPollNotes) FindByID(id string) (*model.Note, error) {
	r.calls++
	return r.MockNoteRepository.FindByID(id)
}

func (r *countingPollNotes) FindByIDWithRelations(id string) (*model.Note, error) {
	r.calls++
	if r.relationsErr != nil {
		return nil, r.relationsErr
	}
	return r.MockNoteRepository.FindByIDWithRelations(id)
}

// 投票の終了の通知は、投票者とノートを、投票者の数によらず同じ回数で引く (#4587)。
// ノートは全員の通知で共有する。
func TestExpiryWorker_ReadsDoNotGrowWithVoters(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	run := func(voters int, batchErr error) (users *countingPollUsers, notes *countingPollNotes) {
		w, polls, votes, noteRepo, userRepo, notif := newWorkerSetup(t, now)
		seedLocalUser(userRepo, "author")
		seedExpiredPoll(t, polls, noteRepo, "n1", "author", now.Add(-time.Minute))
		want := []string{"author"}
		vote := func(id, uid string) {
			require.NoError(t, votes.Create(&model.PollVote{ID: id, NoteID: "n1", UserID: uid}))
		}
		vote("v-gone", "gone")
		seedRemoteUser(userRepo, "remote", "remote.example")
		vote("v-remote", "remote")
		for i := range voters {
			uid := fmt.Sprintf("u%02d", i)
			seedLocalUser(userRepo, uid)
			vote("v-"+uid, uid)
			vote("w-"+uid, uid) // 複数選択の投票では、同じ人が2度出る
			want = append(want, uid)
		}
		users = &countingPollUsers{MockUserRepository: userRepo, batchErr: batchErr}
		notes = &countingPollNotes{MockNoteRepository: noteRepo}
		w.userRepo, w.noteRepo = users, notes

		require.NoError(t, w.Tick(context.Background()))

		got := []string{}
		var shared *model.Note
		for _, in := range notif.snapshot() {
			got = append(got, in.NotifieeID)
			assert.Equal(t, "public", in.NoteVisibility)
			// 読み直さずに済むよう、読んだノートを渡す。
			n, err := in.NoteSource.Note()
			require.NoError(t, err)
			assert.Equal(t, "n1", n.ID)
			if shared == nil {
				shared = n
			}
			assert.Same(t, shared, n)
		}
		assert.ElementsMatch(t, want, got)
		require.NotNil(t, polls.Polls["n1"].NotifiedAt)
		return users, notes
	}

	fewUsers, fewNotes := run(2, nil)
	manyUsers, manyNotes := run(30, nil)
	assert.Equal(t, fewUsers.calls, manyUsers.calls)
	assert.Equal(t, 1, fewNotes.calls)
	assert.Equal(t, 1, manyNotes.calls)

	// まとめて引けなくても、1人ずつ引いて届ける。
	run(3, errors.New("db down"))
}

// ノートが引けなければ、これまでどおりノートの公開範囲を空にして通知する。
func TestExpiryWorker_MissingNoteStillNotifies(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	w, polls, _, noteRepo, userRepo, notif := newWorkerSetup(t, now)
	seedLocalUser(userRepo, "author")
	seedExpiredPoll(t, polls, noteRepo, "n1", "author", now.Add(-time.Minute))
	delete(noteRepo.Notes, "n1")

	require.NoError(t, w.Tick(context.Background()))
	calls := notif.snapshot()
	require.Len(t, calls, 1)
	assert.Empty(t, calls[0].NoteVisibility)
	assert.Nil(t, calls[0].NoteSource, "通知の側に引かせる")
}

// 関連まで引けなかったときも、公開範囲は通知に残す。
func TestExpiryWorker_RelationsFailureKeepsVisibility(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	w, polls, _, noteRepo, userRepo, notif := newWorkerSetup(t, now)
	seedLocalUser(userRepo, "author")
	seedExpiredPoll(t, polls, noteRepo, "n1", "author", now.Add(-time.Minute))
	noteRepo.Notes["n1"].Visibility = model.NoteVisibilityFollowers
	w.noteRepo = &countingPollNotes{MockNoteRepository: noteRepo, relationsErr: errors.New("db down")}

	require.NoError(t, w.Tick(context.Background()))
	calls := notif.snapshot()
	require.Len(t, calls, 1)
	assert.Equal(t, "followers", calls[0].NoteVisibility)
	assert.Nil(t, calls[0].NoteSource, "通知の側に引かせる")
}
