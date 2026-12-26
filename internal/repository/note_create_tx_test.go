package repository

import (
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestNoteRepository_CreateWithTxUsesSuppliedTransaction(t *testing.T) {
	user := insertTestUser(t, "nctx01", "nctxuser")
	defer cleanupUser(t, user.ID)
	repo := NewNoteRepository(testDB)
	note := &model.Note{ID: "nctx01", UserID: user.ID, Visibility: model.NoteVisibilityPublic}
	tx := testDB.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, repo.CreateWithTx(note, tx))
	require.NoError(t, tx.Rollback().Error)
	_, err := repo.FindByID(note.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestCreateWithTx_RequiresTransaction(t *testing.T) {
	assert.ErrorIs(t, NewNoteRepository(testDB).CreateWithTx(&model.Note{}, nil), gorm.ErrInvalidTransaction)
	assert.ErrorIs(t, NewPollRepository(testDB).CreateWithTx(&model.Poll{}, nil), gorm.ErrInvalidTransaction)
}

func TestNoteRepository_CreateThen(t *testing.T) {
	user := insertTestUser(t, "ncthen01", "ncthenuser")
	defer cleanupUser(t, user.ID)
	repo := NewNoteRepository(testDB)
	polls := NewPollRepository(testDB)
	note := &model.Note{ID: "ncthen01", UserID: user.ID, Visibility: model.NoteVisibilityPublic, HasPoll: true}
	poll := &model.Poll{NoteID: note.ID, UserID: user.ID, Choices: []string{"a"}, Votes: []int64{0}, NoteVisibility: model.NoteVisibilityPublic}
	stop := errors.New("stop")

	err := repo.CreateThen(note, func(tx *gorm.DB) error {
		require.NoError(t, polls.CreateWithTx(poll, tx))
		return stop
	})
	require.ErrorIs(t, err, stop)
	_, err = repo.FindByID(note.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = polls.FindByNoteID(note.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)

	require.NoError(t, repo.CreateThen(note, func(tx *gorm.DB) error { return polls.CreateWithTx(poll, tx) }))
	_, err = repo.FindByID(note.ID)
	require.NoError(t, err)
	_, err = polls.FindByNoteID(note.ID)
	require.NoError(t, err)

	// ノートの INSERT が落ちたら、続きを呼ばない。
	called := false
	err = repo.CreateThen(note, func(*gorm.DB) error { called = true; return nil })
	require.Error(t, err)
	assert.False(t, called)
}
