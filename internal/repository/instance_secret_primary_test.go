package repository

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstanceSecretGetOrCreate_ReadsThePrimary pins that the first start of a
// server with a replica can read back the secret it has just written.
//
// レプリカの遅延は、同じ DB の中の空の schema で模す (note_primary_test.go と同じ形)。
func TestInstanceSecretGetOrCreate_ReadsThePrimary(t *testing.T) {
	const replicaSchema, key = "repo_secret_probe_replica", "test-primary"
	require.NoError(t, testDB.Exec("CREATE SCHEMA IF NOT EXISTS "+replicaSchema).Error)
	t.Cleanup(func() { testDB.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	var primarySchema string
	require.NoError(t, testDB.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	require.NoError(t, testDB.Exec(fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s."instance_secret" (LIKE "%s"."instance_secret" INCLUDING ALL)`, replicaSchema, primarySchema)).Error)
	gdb := openWithReplicaSchema(t, primarySchema, replicaSchema)
	cleanupInstanceSecret(t, key)
	t.Cleanup(func() { cleanupInstanceSecret(t, key) })

	first, err := NewInstanceSecretRepository(gdb).GetOrCreate(key)
	require.NoError(t, err)
	second, err := NewInstanceSecretRepository(gdb).GetOrCreate(key)
	require.NoError(t, err)
	assert.Equal(t, first, second)

	// テストの前提: 素の SELECT はレプリカへ振られて空振りする。
	var onReplica []string
	require.NoError(t, gdb.Table("instance_secret").Where("key = ?", key).Pluck("key", &onReplica).Error)
	require.Empty(t, onReplica)
}
