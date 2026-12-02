package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// #4318: note."updatedAt" exists, round-trips through Create / UpdateFields /
// FindByID, and stays NULL for a note that was never edited.
func TestNote_UpdatedAtColumn(t *testing.T) {
	repo := NewNoteRepository(testDB)
	u := insertTestUser(t, "u_updat_0", "updatedatuser")
	defer cleanupUser(t, u.ID)
	id := "note_updatedat_0000000000000000a"
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "note" WHERE id = ?`, id) })

	require.NoError(t, repo.Create(&model.Note{ID: id, UserID: u.ID, Visibility: model.NoteVisibilityPublic}))
	got, err := repo.FindByID(id)
	require.NoError(t, err)
	assert.Nil(t, got.UpdatedAt, "編集していないノートは NULL")

	// GORM が UpdatedAt を自動で書かないこと。ほかの列の更新で編集済みにしない。
	require.NoError(t, repo.UpdateFields(id, map[string]any{"renoteCount": 1}))
	got, err = repo.FindByID(id)
	require.NoError(t, err)
	assert.Nil(t, got.UpdatedAt, "ほかの列の更新で編集日時を入れない")

	edited := time.Date(2026, 12, 2, 3, 4, 5, 123456000, time.UTC)
	require.NoError(t, repo.UpdateFields(id, map[string]any{"updatedAt": edited}))
	got, err = repo.FindByID(id)
	require.NoError(t, err)
	require.NotNil(t, got.UpdatedAt)
	assert.True(t, edited.Equal(*got.UpdatedAt), "got %v", got.UpdatedAt)
}

// #4318: the conditional write used for remote edits skips a note whose stored
// edit time is newer, so a concurrent older edit cannot overwrite a newer one.
func TestNote_UpdateFieldsUnlessEditedAfter(t *testing.T) {
	repo := NewNoteRepository(testDB)
	u := insertTestUser(t, "u_updat_1", "updatedatuser1")
	defer cleanupUser(t, u.ID)
	id := "note_updatedat_0000000000000000b"
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "note" WHERE id = ?`, id) })
	require.NoError(t, repo.Create(&model.Note{ID: id, UserID: u.ID, Visibility: model.NoteVisibilityPublic}))

	t1 := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	text := func(s string) map[string]any { return map[string]any{"text": s} }

	wrote, err := repo.UpdateFieldsUnlessEditedAfter(id, map[string]any{"text": "v2", "updatedAt": t2}, t2)
	require.NoError(t, err)
	assert.True(t, wrote, "NULL なら書く")

	wrote, err = repo.UpdateFieldsUnlessEditedAfter(id, text("v1"), t1)
	require.NoError(t, err)
	assert.False(t, wrote, "保存済みより古い編集は書かない")

	wrote, err = repo.UpdateFieldsUnlessEditedAfter(id, text("v2b"), t2)
	require.NoError(t, err)
	assert.True(t, wrote, "同じ日時なら書く")

	got, err := repo.FindByID(id)
	require.NoError(t, err)
	require.NotNil(t, got.Text)
	assert.Equal(t, "v2b", *got.Text)
	require.NotNil(t, got.UpdatedAt)
	assert.True(t, t2.Equal(*got.UpdatedAt))
}

// #4318: AdvanceNoteEditedAt moves the edit time forward but never back, and
// fills a NULL.
func TestNote_AdvanceNoteEditedAt(t *testing.T) {
	repo := NewNoteRepository(testDB)
	u := insertTestUser(t, "u_updat_2", "updatedatuser2")
	defer cleanupUser(t, u.ID)
	id := "note_updatedat_0000000000000000c"
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "note" WHERE id = ?`, id) })
	require.NoError(t, repo.Create(&model.Note{ID: id, UserID: u.ID, Visibility: model.NoteVisibilityPublic}))

	t1 := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	read := func() time.Time {
		t.Helper()
		got, err := repo.FindByID(id)
		require.NoError(t, err)
		require.NotNil(t, got.UpdatedAt)
		return *got.UpdatedAt
	}

	require.NoError(t, repo.UpdateFields(id, map[string]any{"updatedAt": AdvanceNoteEditedAt(t1)}))
	assert.True(t, t1.Equal(read()), "NULL なら入れる")

	require.NoError(t, repo.UpdateFields(id, map[string]any{"updatedAt": AdvanceNoteEditedAt(t1.Add(-time.Minute))}))
	assert.True(t, t1.Equal(read()), "古い日時では戻さない")

	require.NoError(t, repo.UpdateFields(id, map[string]any{"updatedAt": AdvanceNoteEditedAt(t1.Add(time.Minute))}))
	assert.True(t, t1.Add(time.Minute).Equal(read()), "新しい日時なら進める")
}
