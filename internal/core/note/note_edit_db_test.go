package note_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// #4319: an edit writes every changed column with types PostgreSQL accepts
// (empty arrays rather than NULL, the edit time) and a re-read sees them.
func TestEdit_WritesColumnsToDB(t *testing.T) {
	db := requireCreateDB(t)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	noteRepo := repository.NewNoteRepository(db)
	svc := note.NewCreateService(noteRepo, repository.NewPollRepository(db), idGen, nil, nil, nil, nil, nil, nil, nil)
	svc.SetUserRepo(repository.NewCachedUserRepository(repository.NewUserRepository(db)))

	const uid = "u_edit4319"
	cleanup := func() {
		db.Exec(`DELETE FROM "note" WHERE "userId" = ?`, uid)
		db.Exec(`DELETE FROM "user" WHERE id = ?`, uid)
	}
	cleanup()
	t.Cleanup(cleanup)
	user := &model.User{ID: uid, Username: "edit4319", UsernameLower: "edit4319", AvatarDecorations: datatypes.JSON([]byte("[]"))}
	require.NoError(t, db.Create(user).Error)

	text := "before #old :smile:"
	created, err := svc.Create(note.CreateInput{User: user, Text: &text, Visibility: model.NoteVisibilityPublic})
	require.NoError(t, err)
	require.Nil(t, created.UpdatedAt)

	// 本文だけのノートにし、タグと絵文字を空にする (空配列を NULL にしない)。
	plain := "after"
	_, err = svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &plain})
	require.NoError(t, err)

	got, err := noteRepo.FindByID(created.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Text)
	assert.Equal(t, "after", *got.Text)
	assert.Nil(t, got.CW)
	assert.Empty(t, got.Tags)
	assert.Empty(t, got.Emojis)
	assert.Empty(t, got.FileIDs)
	require.NotNil(t, got.UpdatedAt, "編集日時を書く")
	assert.Equal(t, model.NoteVisibilityPublic, got.Visibility)

	// 保存済みの編集日時がこのプロセスの時計より後 (別のプロセスの時計が進んでいた、
	// 並んだ編集が先に書いた) でも、編集は通り、編集日時は戻さない。
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	require.NoError(t, noteRepo.UpdateFields(created.ID, map[string]any{"updatedAt": future}))
	again := "again"
	_, err = svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &again})
	require.NoError(t, err)
	got, err = noteRepo.FindByID(created.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Text)
	assert.Equal(t, "again", *got.Text)
	require.NotNil(t, got.UpdatedAt)
	assert.True(t, future.Equal(*got.UpdatedAt), "編集日時を戻さない")
}
