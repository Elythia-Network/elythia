package repository

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/testutil"
)

// 送られた順のまま、存在する id だけを重複なしで返す。レプリカへの複製が遅れて
// いても、primary に在る利用者を落とさない。
func TestUserRepository_FilterExistingIDsOnPrimary(t *testing.T) {
	const replicaSchema = "repo_user_existing_replica"
	require.NoError(t, testDB.Exec("CREATE SCHEMA IF NOT EXISTS "+replicaSchema).Error)
	t.Cleanup(func() { testDB.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	require.NoError(t, testDB.Exec(fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s."user" (LIKE "user" INCLUDING ALL)`, replicaSchema)).Error)
	var primarySchema string
	require.NoError(t, testDB.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	repo := NewUserRepository(openWithReplicaSchema(t, primarySchema, replicaSchema))

	a := insertTestUser(t, "u_exist_a", "existusera")
	defer cleanupUser(t, a.ID)
	b := insertTestUser(t, "u_exist_b", "existuserb")
	defer cleanupUser(t, b.ID)

	got, err := repo.FilterExistingIDsOnPrimary([]string{b.ID, "ghost", strings.Repeat("x", 100), "nul\x00", a.ID, b.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{b.ID, a.ID}, got)

	// nil を返すと、配列の列へ NULL を書いてしまう。
	for _, ids := range [][]string{nil, {"ghost"}, {"nul\x00"}} {
		got, err = repo.FilterExistingIDsOnPrimary(ids)
		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	}

	// パラメータの数の上限 (65535) を超える件数でも引ける。テスト用の接続は simple
	// protocol で上限が無いので、本番と同じ extended protocol で繋ぐ。
	extended, err := gorm.Open(postgres.Open(testutil.TestDSNForSchema(primarySchema)), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := extended.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	many := make([]string, 70000)
	for i := range many {
		many[i] = fmt.Sprintf("ghost%d", i)
	}
	got, err = NewUserRepository(extended).FilterExistingIDsOnPrimary(append(many, a.ID))
	require.NoError(t, err)
	assert.Equal(t, []string{a.ID}, got)
}
