package repository

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPerUserChartTables_MatchSchema checks that PerUserChartTables lists
// every per-user chart table the migrations create, so a new per-user chart
// is not left out of the purge (#4335).
func TestPerUserChartTables_MatchSchema(t *testing.T) {
	var tables []string
	require.NoError(t, testDB.Raw(`SELECT tablename FROM pg_tables
		WHERE schemaname = current_schema() AND tablename LIKE '\_\_chart%per\_user\_%'`).Scan(&tables).Error)
	require.NotEmpty(t, tables, "利用者別のチャートの表を拾えていない")
	assert.ElementsMatch(t, tables, PerUserChartTables)
}

// TestDeletedUserChartPurger_PurgesDeletedUsers checks that the purge deletes,
// from every per-user chart table, the rows of a deleted user and of a user
// that no longer exists, and keeps the rows of a user that exists (#4335).
func TestDeletedUserChartPurger_PurgesDeletedUsers(t *testing.T) {
	alive := insertTestUser(t, "ucp4335a", "ucpAlive")
	defer cleanupUser(t, alive.ID)
	deleted := insertTestUser(t, "ucp4335d", "ucpDel")
	defer cleanupUser(t, deleted.ID)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isDeleted" = true WHERE id = ?`, deleted.ID).Error)
	groups := []string{alive.ID, deleted.ID, "ucp4335_gone"}
	for _, table := range PerUserChartTables {
		del := `DELETE FROM "` + table + `" WHERE "group" IN ?`
		require.NoError(t, testDB.Exec(del, groups).Error, table)
		t.Cleanup(func() { testDB.Exec(del, groups) })
		for i, g := range groups {
			require.NoError(t, testDB.Exec(`INSERT INTO "`+table+`" ("date", "group") VALUES (?, ?)`, 4335000+i, g).Error, table)
		}
	}

	n, err := NewDeletedUserChartPurger(testDB).PurgeDeletedUserCharts(context.Background())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(2*len(PerUserChartTables)))
	for _, table := range PerUserChartTables {
		var left []string
		require.NoError(t, testDB.Raw(`SELECT "group" FROM "`+table+`" WHERE "group" IN ?`, groups).Scan(&left).Error)
		assert.Equal(t, []string{alive.ID}, left, "%s: 消した利用者の行が残っているか、残っている利用者の行を消した", table)
	}

	n, err = NewDeletedUserChartPurger(testDB).PurgeDeletedUserCharts(context.Background())
	require.NoError(t, err)
	assert.Zero(t, n, "2 回目は何も消さない")
}

// TestDeletedUserChartPurger_ContinuesAfterTableError checks that a table the
// purge fails on does not stop the other tables, and that the error is
// returned (#4335).
func TestDeletedUserChartPurger_ContinuesAfterTableError(t *testing.T) {
	saved := PerUserChartTables
	t.Cleanup(func() { PerUserChartTables = saved })
	PerUserChartTables = []string{"__chart__no_such_table_4335", "__chart__per_user_notes"}
	require.NoError(t, testDB.Exec(`INSERT INTO "__chart__per_user_notes" ("date", "group") VALUES (4335100, 'ucp4335_err_gone')`).Error)
	defer testDB.Exec(`DELETE FROM "__chart__per_user_notes" WHERE "group" = 'ucp4335_err_gone'`)

	n, err := NewDeletedUserChartPurger(testDB).PurgeDeletedUserCharts(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "__chart__no_such_table_4335")
	assert.GreaterOrEqual(t, n, int64(1), "失敗した表の後の表を消していない")
	var left int64
	require.NoError(t, testDB.Raw(`SELECT count(*) FROM "__chart__per_user_notes" WHERE "group" = 'ucp4335_err_gone'`).Scan(&left).Error)
	assert.Zero(t, left)
}

// TestDeletedUserChartPurger_StopsWhenCanceled checks that a canceled ctx
// keeps the purge from deleting any row, and that the ctx error is returned
// (#4335).
func TestDeletedUserChartPurger_StopsWhenCanceled(t *testing.T) {
	require.NoError(t, testDB.Exec(`INSERT INTO "__chart__per_user_notes" ("date", "group") VALUES (4335200, 'ucp4335_cancel_gone')`).Error)
	defer testDB.Exec(`DELETE FROM "__chart__per_user_notes" WHERE "group" = 'ucp4335_cancel_gone'`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	n, err := NewDeletedUserChartPurger(testDB).PurgeDeletedUserCharts(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, n)
	var left int64
	require.NoError(t, testDB.Raw(`SELECT count(*) FROM "__chart__per_user_notes" WHERE "group" = 'ucp4335_cancel_gone'`).Scan(&left).Error)
	assert.Equal(t, int64(1), left, "止めた後に表を消した")
}
