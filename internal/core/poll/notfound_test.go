package poll_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/poll"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type dbFailingNoteRepo struct {
	*testutil.MockNoteRepository
	err error
}

func (r *dbFailingNoteRepo) FindByIDWithUser(string) (*model.Note, error) { return nil, r.err }

type dbFailingPollRepo struct {
	*testutil.MockPollRepository
	err error
}

func (r *dbFailingPollRepo) FindByNoteID(string) (*model.Poll, error) { return nil, r.err }

// **DB 障害を ErrNoteNotFound / ErrNoPoll に丸めないこと** (#2799)。
func TestVote_DBFailureIsNotNotFound(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	idGen, _ := id.NewGenerator("aidx")
	me := &model.User{ID: "u1"}

	t.Run("note lookup", func(t *testing.T) {
		svc := poll.NewService(
			&dbFailingNoteRepo{MockNoteRepository: testutil.NewMockNoteRepository(), err: dbErr},
			testutil.NewMockPollRepository(), testutil.NewMockPollVoteRepository(), nil, idGen, nil)
		err := svc.Vote(me, "n1", 0)
		require.Error(t, err)
		assert.False(t, errors.Is(err, poll.ErrNoteNotFound),
			"DB 障害が not-found に丸められている")
		assert.ErrorIs(t, err, dbErr)
	})

	t.Run("poll lookup", func(t *testing.T) {
		noteRepo := testutil.NewMockNoteRepository()
		// **HasPoll を立てる。** false だと poll lookup の手前で ErrNoPoll が
		// 返り、guard に到達しない。
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u2", Visibility: model.NoteVisibilityPublic, HasPoll: true,
		}
		svc := poll.NewService(noteRepo, &dbFailingPollRepo{
			MockPollRepository: testutil.NewMockPollRepository(), err: dbErr,
		}, testutil.NewMockPollVoteRepository(), nil, idGen, nil)

		err := svc.Vote(me, "n1", 0)
		require.Error(t, err)
		assert.False(t, errors.Is(err, poll.ErrNoPoll),
			"DB 障害が「投票が無い」に化けている")
	})
}
