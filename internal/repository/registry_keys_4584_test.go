package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/elythia-network/elythia/internal/model"
)

func TestRegistryRepository_KeysWithoutValues(t *testing.T) {
	repo := NewRegistryRepository(testDB)
	createTestUser(t, "reg_keys")
	defer cleanupRegistry(t, "reg_keys")
	domain := "app"
	for _, it := range []model.RegistryItem{
		{ID: "rk_1", Key: "a", Value: []byte(`{"big": true}`), Scope: []string{"s"}},
		{ID: "rk_2", Key: "b", Value: []byte(`1`), Scope: []string{"s"}},
		{ID: "rk_3", Key: "other-scope", Value: []byte(`1`), Scope: []string{"t"}},
		{ID: "rk_4", Key: "other-domain", Value: []byte(`1`), Scope: []string{"s"}, Domain: &domain},
	} {
		it.UserID = "reg_keys"
		require.NoError(t, repo.Set(&it))
	}
	// TS 版から引き継いだ DB には、同じキーの行が 2 つありうる。
	require.NoError(t, testDB.Exec(`INSERT INTO "registry_item" (id, "userId", "key", "value", "scope", "updatedAt")
		SELECT 'rk_5', "userId", "key", "value", "scope", now() FROM "registry_item" WHERE id = 'rk_1'`).Error)

	keys, err := repo.Keys("reg_keys", []string{"s"}, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a", "b"}, keys)
	keys, err = repo.Keys("reg_keys", []string{"s"}, &domain)
	require.NoError(t, err)
	assert.Equal(t, []string{"other-domain"}, keys)
	keys, err = repo.Keys("reg_keys", []string{"none"}, nil)
	require.NoError(t, err)
	assert.NotNil(t, keys, "the API returns [], not null")
	assert.Empty(t, keys)
	keys, err = repo.Keys("reg_keys", []string{"\x00"}, nil)
	require.NoError(t, err)
	assert.Empty(t, keys)
	_, err = NewRegistryRepository(cancelledDB(t)).Keys("reg_keys", []string{"s"}, nil)
	require.Error(t, err)
	_, err = NewRegistryRepository(cancelledDB(t)).KeysWithType("reg_keys", []string{"s"}, nil)
	require.Error(t, err)

	rec := &tracedSQL{Interface: logger.Discard}
	types, err := NewRegistryRepository(testDB.Session(&gorm.Session{Logger: rec})).KeysWithType("reg_keys", []string{"s"}, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"a": "object", "b": "number"}, types)
	assert.Contains(t, rec.sql, `jsonb_typeof("value")`)
	assert.NotContains(t, rec.sql, "*")
}
