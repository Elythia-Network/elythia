package repository

import (
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 000226 deletes the mutes of oneself and keeps the others.
func TestMigration000226_DeletesSelfMutings(t *testing.T) {
	a := insertTestUser(t, "u_m226_a", "u_m226_a")
	defer cleanupUser(t, a.ID)
	b := insertTestUser(t, "u_m226_b", "u_m226_b")
	defer cleanupUser(t, b.ID)
	for _, m := range []*model.Muting{
		{ID: "m226_self", MuterID: a.ID, MuteeID: a.ID},
		{ID: "m226_ab", MuterID: a.ID, MuteeID: b.ID},
		{ID: "m226_ba", MuterID: b.ID, MuteeID: a.ID},
	} {
		require.NoError(t, testDB.Create(m).Error)
	}
	defer testDB.Exec(`DELETE FROM "muting" WHERE id LIKE 'm226_%'`)

	require.NoError(t, testDB.Exec(migrationSQL(t, "000226_delete_self_muting.up.sql")).Error)
	var ids []string
	require.NoError(t, testDB.Raw(`SELECT id FROM "muting" WHERE id LIKE 'm226_%' ORDER BY id`).Scan(&ids).Error)
	assert.Equal(t, []string{"m226_ab", "m226_ba"}, ids)
}
