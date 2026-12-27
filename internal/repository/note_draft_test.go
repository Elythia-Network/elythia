package repository

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNoteDraftRepository_Full(t *testing.T) {
	repo := NewNoteDraftRepository(testDB)
	user := insertTestUser(t, "u_draft_1", "draftuser")
	defer cleanupUser(t, user.ID)

	text := "draft text"
	// Create
	draft := &model.NoteDraft{
		ID:         "draft_1",
		UserID:     user.ID,
		Text:       &text,
		Visibility: "public",
	}
	require.NoError(t, repo.Create(draft))
	defer testDB.Exec(`DELETE FROM "note_draft" WHERE id = ?`, draft.ID)

	// FindByIDAndUser
	found, err := repo.FindByIDAndUser("draft_1", user.ID)
	require.NoError(t, err)
	assert.Equal(t, "draft text", *found.Text)

	// FindByIDAndUser - not found
	_, err = repo.FindByIDAndUser("ghost", user.ID)
	assert.Error(t, err)

	// FindByID (= ownership 非考慮、worker 経路 / #1040)
	foundByID, err := repo.FindByID("draft_1")
	require.NoError(t, err)
	assert.Equal(t, "draft text", *foundByID.Text)
	_, err = repo.FindByID("ghost")
	assert.Error(t, err)

	// ListByUser
	list, err := repo.ListByUser(user.ID, "", "", nil, 10)
	require.NoError(t, err)
	assert.Len(t, list, 1)

	// CountScheduledByUser (#1040): 通常 draft は isActuallyScheduled=false なので 0
	scheduled, err := repo.CountScheduledByUser(user.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), scheduled)

	// ListByUser - default limit
	list2, err := repo.ListByUser(user.ID, "", "", nil, 0)
	require.NoError(t, err)
	assert.Len(t, list2, 1)

	// ListByUser pagination + scheduled filter (#1538). draft.ID は aidx で
	// keyset pagination する。untilId=自身の id 未満 → 該当 0、scheduled=true
	// フィルタ → 通常 draft (isActuallyScheduled=false) は除外。
	only := list[0]
	emptyByUntil, err := repo.ListByUser(user.ID, "", only.ID, nil, 10)
	require.NoError(t, err)
	assert.Empty(t, emptyByUntil, "untilId=自身の id では < cursor に該当無し")

	emptyBySince, err := repo.ListByUser(user.ID, only.ID, "", nil, 10)
	require.NoError(t, err)
	assert.Empty(t, emptyBySince, "sinceId=自身の id では > cursor に該当無し")

	wantScheduled := true
	noScheduled, err := repo.ListByUser(user.ID, "", "", &wantScheduled, 10)
	require.NoError(t, err)
	assert.Empty(t, noScheduled, "scheduled=true フィルタで通常 draft は除外")

	wantNotScheduled := false
	stillThere, err := repo.ListByUser(user.ID, "", "", &wantNotScheduled, 10)
	require.NoError(t, err)
	assert.Len(t, stillThere, 1, "scheduled=false フィルタは通常 draft を含む")

	// Update
	newText := "updated text"
	found.Text = &newText
	require.NoError(t, repo.Update(found))
	updated, err := repo.FindByIDAndUser("draft_1", user.ID)
	require.NoError(t, err)
	assert.Equal(t, "updated text", *updated.Text)

	// CountByUser
	count, err := repo.CountByUser(user.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)

	// Delete: 該当行が存在するので RowsAffected = 1
	rows, err := repo.Delete("draft_1", user.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), rows)
	_, err = repo.FindByIDAndUser("draft_1", user.ID)
	assert.Error(t, err)

	// CountByUser after delete
	count, err = repo.CountByUser(user.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), count)

	// Delete on already-removed draft: 0 rows affected, no error。
	// handler 側の "no such draft" 判定はこの 0 を見て 404 を返す。
	rows, err = repo.Delete("draft_1", user.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), rows)
}

// TestNoteDraftRepository_DeleteReportingScheduled pins what is reported for a
// scheduled draft, a plain one, somebody else's and a missing one.
func TestNoteDraftRepository_DeleteReportingScheduled(t *testing.T) {
	repo := NewNoteDraftRepository(testDB)
	user := insertTestUser(t, "u_ddrs", "ddrs")
	defer cleanupUser(t, user.ID)
	at := time.Now().Add(time.Hour)
	require.NoError(t, repo.Create(&model.NoteDraft{ID: "ddrs_s", UserID: user.ID, Visibility: "public", ScheduledAt: &at, IsActuallyScheduled: true}))
	require.NoError(t, repo.Create(&model.NoteDraft{ID: "ddrs_p", UserID: user.ID, Visibility: "public"}))

	for _, tc := range []struct {
		id, userID         string
		deleted, scheduled bool
	}{
		{"ddrs_s", "somebody_else", false, false},
		{"ddrs_s", user.ID, true, true},
		{"ddrs_s", user.ID, false, false},
		{"ddrs_p", user.ID, true, false},
	} {
		deleted, scheduled, err := repo.DeleteReportingScheduled(tc.id, tc.userID)
		require.NoError(t, err)
		assert.Equal(t, tc.deleted, deleted, "%+v", tc)
		assert.Equal(t, tc.scheduled, scheduled, "%+v", tc)
	}
	count, err := repo.CountByUser(user.ID)
	require.NoError(t, err)
	assert.Zero(t, count)
}

// Update writes zero values too, and does not bring back a draft that was
// published or deleted in the meantime.
func TestNoteDraftRepository_UpdateOnlyLiveRows(t *testing.T) {
	repo := NewNoteDraftRepository(testDB)
	u := insertTestUser(t, "u_drgone", "drgone")
	t.Cleanup(func() { cleanupUser(t, u.ID) })
	text, at := "before", time.Now().Add(time.Hour)
	d := &model.NoteDraft{ID: "d_drgone", UserID: u.ID, Visibility: "public", Text: &text, ScheduledAt: &at, IsActuallyScheduled: true}
	require.NoError(t, repo.Create(d))
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "note_draft" WHERE id = ?`, d.ID) })

	d.Text, d.ScheduledAt, d.IsActuallyScheduled, d.Visibility = nil, nil, false, "home"
	require.NoError(t, repo.Update(d))
	got, err := repo.FindByIDAndUser(d.ID, u.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Text)
	assert.Nil(t, got.ScheduledAt)
	assert.False(t, got.IsActuallyScheduled)
	assert.Equal(t, "home", string(got.Visibility))

	_, err = repo.Delete(d.ID, u.ID)
	require.NoError(t, err)
	require.ErrorIs(t, repo.Update(d), ErrNotFound)
	_, err = repo.FindByIDAndUser(d.ID, u.ID)
	assert.True(t, IsNotFound(err), "the draft must stay deleted: %v", err)
}

// Unschedule only clears the schedule it was asked to clear.
func TestNoteDraftRepository_Unschedule(t *testing.T) {
	repo := NewNoteDraftRepository(testDB)
	u := insertTestUser(t, "u_unsch", "unschuser")
	defer cleanupUser(t, u.ID)
	at := time.Now().Add(time.Hour)
	require.NoError(t, repo.Create(&model.NoteDraft{ID: "d_unsch", UserID: u.ID, Visibility: "public", IsActuallyScheduled: true, ScheduledAt: &at}))
	d, err := repo.FindByID("d_unsch")
	require.NoError(t, err)
	require.NotNil(t, d.ScheduledAt)

	ok, err := repo.Unschedule("d_unsch", d.ScheduledAt.Add(time.Minute))
	require.NoError(t, err)
	assert.False(t, ok)
	for _, want := range []bool{true, false} {
		ok, err = repo.Unschedule("d_unsch", *d.ScheduledAt)
		require.NoError(t, err)
		assert.Equal(t, want, ok)
	}
	d, err = repo.FindByID("d_unsch")
	require.NoError(t, err)
	assert.False(t, d.IsActuallyScheduled)
	assert.Nil(t, d.ScheduledAt)
}
