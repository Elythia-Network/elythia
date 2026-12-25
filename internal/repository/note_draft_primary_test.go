package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// TestNoteDraftFindByID_ReadsThePrimary pins that the scheduled note job sees
// the current draft even when dbresolver routes SELECTs to a lagging replica.
//
// レプリカの遅延は、同じ DB の中の空の schema で模す (note_primary_test.go と同じ形)。
func TestNoteDraftFindByID_ReadsThePrimary(t *testing.T) {
	replicaSchema := "repo_draft_probe_replica"
	require.NoError(t, testDB.Exec("CREATE SCHEMA IF NOT EXISTS "+replicaSchema).Error)
	t.Cleanup(func() { testDB.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	var primarySchema string
	require.NoError(t, testDB.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	require.NoError(t, testDB.Exec(fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s."note_draft" (LIKE "%s"."note_draft" INCLUDING ALL)`, replicaSchema, primarySchema)).Error)
	gdb := openWithReplicaSchema(t, primarySchema, replicaSchema)

	u := insertTestUser(t, "u_drpri", "drpri")
	t.Cleanup(func() { cleanupUser(t, u.ID) })
	at := time.Now().Add(time.Hour)
	require.NoError(t, NewNoteDraftRepository(testDB).Create(&model.NoteDraft{
		ID: "d_drpri", UserID: u.ID, Visibility: "public", ScheduledAt: &at, IsActuallyScheduled: true,
	}))
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "note_draft" WHERE id = ?`, "d_drpri") })

	// テストの前提: 素の SELECT はレプリカへ振られて空振りする。
	var onReplica []string
	require.NoError(t, gdb.Model(&model.NoteDraft{}).Where("id = ?", "d_drpri").Pluck("id", &onReplica).Error)
	require.Empty(t, onReplica)

	d, err := NewNoteDraftRepository(gdb).FindByID("d_drpri")
	require.NoError(t, err)
	assert.True(t, d.IsActuallyScheduled)
	d, err = NewNoteDraftRepository(gdb).FindByIDAndUser("d_drpri", u.ID)
	require.NoError(t, err)
	assert.True(t, d.IsActuallyScheduled)
}
