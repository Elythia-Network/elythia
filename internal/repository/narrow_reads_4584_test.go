package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// 使わない大きな列を読まない (#4584)。

func TestBubbleGameRepository_RankingLeavesOutTheLogs(t *testing.T) {
	repo := NewBubbleGameRepository(testDB)
	u := insertTestUser(t, "bg_nologs", "bgnologs")
	defer cleanupUser(t, u.ID)
	require.NoError(t, repo.Create(&model.BubbleGameRecord{
		ID: "bg_nologs", UserID: u.ID, SeededAt: time.Now(), Seed: "s", GameVersion: 3,
		GameMode: "nologs", Score: 7, Logs: datatypes.JSON(`[[1,2]]`),
	}))
	defer cleanupBubbleGame(t, "bg_nologs")

	got, err := repo.Ranking("nologs", 10)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Empty(t, got[0].Logs)
	assert.Equal(t, 7, got[0].Score)
	require.NotNil(t, got[0].User)
	assert.Equal(t, u.Username, got[0].User.Username)
}

func TestRetentionAggregationRepository_ListRecentLeavesOutTheUsers(t *testing.T) {
	repo := NewRetentionAggregationRepository(testDB)
	require.NoError(t, repo.Insert(&model.RetentionAggregation{
		ID: "zz_nousers", CreatedAt: time.Now(), UpdatedAt: time.Now(), DateKey: "nousers",
		UserIDs: model.StringArray{"u1", "u2"}, UsersCount: 2, Data: datatypes.JSON(`{"a": 1}`),
	}))
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "retention_aggregation" WHERE id = 'zz_nousers'`) })

	got, err := repo.ListRecent(1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "zz_nousers", got[0].ID)
	assert.Empty(t, got[0].UserIDs)
	assert.Equal(t, 2, got[0].UsersCount)
	assert.JSONEq(t, `{"a": 1}`, string(got[0].Data))
	assert.False(t, got[0].CreatedAt.IsZero())
}

func TestNoteRepository_FeedLeavesOutTheRelations(t *testing.T) {
	u := insertTestUser(t, "u_feedrel", "feedrel")
	defer cleanupUser(t, u.ID)
	defer testDB.Exec(`DELETE FROM "note" WHERE "userId" = ?`, u.ID)
	repo := NewNoteRepository(testDB)
	text := "hello"
	require.NoError(t, repo.Create(&model.Note{ID: "feedrel_1", UserID: u.ID, Text: &text, Visibility: model.NoteVisibilityPublic}))

	got, err := repo.ListPublicNotesForFeed(u.ID, 20)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "hello", *got[0].Text)
	assert.Nil(t, got[0].User)
}
