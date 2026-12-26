package note_test

import (
	"testing"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// pollInsertThenFail inserts the poll and then fails, like an error between
// the poll INSERT and the commit.
type pollInsertThenFail struct{ repository.PollRepository }

func (r pollInsertThenFail) CreateWithTx(poll *model.Poll, tx *gorm.DB) error {
	if err := r.PollRepository.CreateWithTx(poll, tx); err != nil {
		return err
	}
	return errStub
}

// ノートと投票は、片方だけが残らないように同じトランザクションで書く。ローカルの
// 作者 (行ロックを取る枝) と、それ以外の枝の両方で確かめる。
func TestCreateService_NoteAndPollAreStoredTogether(t *testing.T) {
	db := requireCreateDB(t)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	const uid = "u_polltx4574"
	cleanup := func() {
		db.Exec(`DELETE FROM "poll" WHERE "userId" = ?`, uid)
		db.Exec(`DELETE FROM "note" WHERE "userId" = ?`, uid)
		db.Exec(`DELETE FROM "user" WHERE id = ?`, uid)
	}
	cleanup()
	t.Cleanup(cleanup)
	author := &model.User{ID: uid, Username: "polltx4574", UsernameLower: "polltx4574", AvatarDecorations: datatypes.JSON([]byte("[]"))}
	require.NoError(t, db.Create(author).Error)
	count := func(table string) (n int64) {
		require.NoError(t, db.Table(table).Where(`"userId" = ?`, uid).Count(&n).Error)
		return n
	}

	for _, locked := range []bool{false, true} {
		name := "without the author lock"
		if locked {
			name = "with the author lock"
		}
		t.Run(name, func(t *testing.T) {
			polls := repository.NewPollRepository(db)
			build := func(polls repository.PollRepository) *note.CreateService {
				svc := note.NewCreateService(repository.NewNoteRepository(db), polls, idGen, nil, nil, nil, nil, nil, nil, nil)
				if locked {
					svc.SetLocalFederationLocker(repository.NewLocalFederationRepository(db))
				}
				return svc
			}
			text := "which?"
			in := note.CreateInput{User: author, Text: &text, Poll: &note.PollInput{Choices: []string{"a", "b"}}}
			notesBefore, pollsBefore := count("note"), count("poll")

			_, err := build(pollInsertThenFail{polls}).Create(in)
			require.ErrorIs(t, err, errStub)
			assert.Equal(t, notesBefore, count("note"), "投票の無いノートを残さない")
			assert.Equal(t, pollsBefore, count("poll"))

			created, err := build(polls).Create(in)
			require.NoError(t, err)
			var row model.Note
			require.NoError(t, db.First(&row, "id = ?", created.ID).Error)
			assert.True(t, row.HasPoll)
			stored, err := polls.FindByNoteID(created.ID)
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, []string(stored.Choices))
			assert.Equal(t, []int64{0, 0}, []int64(stored.Votes))
		})
	}
}
