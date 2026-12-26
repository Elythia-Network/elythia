package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const profileEmailIndex = "IDX_user_profile_email"

// 000222 adds the partial index and its down removes only that.
func TestMigration222_ProfileEmailIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate222")
	require.NoError(t, runMigrate(func() error { return m.Migrate(221) }))
	before := perfIndexState(t, db)
	require.NotContains(t, before, profileEmailIndex)

	require.NoError(t, runMigrate(func() error { return m.Migrate(222) }))
	require.True(t, perfIndexState(t, db)[profileEmailIndex], "the index must exist and be valid")

	require.NoError(t, runMigrate(func() error { return m.Migrate(221) }))
	assert.Equal(t, before, perfIndexState(t, db))
}

// Signing up checks the address without authentication, so the lookups by
// address must not read the whole table, also under a generic plan.
func TestProfileEmailLookups_UseIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "profileemailplan")
	require.NoError(t, runMigrate(m.Up))
	require.NoError(t, db.Exec(`INSERT INTO "user" ("id", "username", "usernameLower")
		SELECT 'u' || i, 'u' || i, 'u' || i FROM generate_series(1, 5000) i`).Error)
	require.NoError(t, db.Exec(`INSERT INTO "user_profile" ("userId", "email", "emailVerified")
		SELECT 'u' || i, CASE WHEN i % 50 = 0 THEN 'u' || i || '@example.com' END, true FROM generate_series(1, 5000) i`).Error)

	lookups := map[string]func(*gorm.DB){
		"EmailVerifiedInUse": func(s *gorm.DB) {
			used, err := NewUserRepository(s).EmailVerifiedInUse("u1500@example.com")
			require.NoError(t, err)
			require.True(t, used)
		},
		"FindProfileByEmail": func(s *gorm.DB) {
			p, err := NewUserRepository(s).FindProfileByEmail("u1500@example.com")
			require.NoError(t, err)
			require.Equal(t, "u1500", p.UserID)
		},
		"LockVerifiedEmail": func(s *gorm.DB) {
			used, err := LockVerifiedEmail(s, "u1500@example.com", "u1")
			require.NoError(t, err)
			require.True(t, used)
		},
	}
	for name, lookup := range lookups {
		sql, vars := recordSQL(t, db, lookup)
		require.Contains(t, sql, `"email" = `, name)
		for _, analyzed := range []bool{false, true} {
			if analyzed {
				require.NoError(t, db.Exec(`ANALYZE "user_profile"`).Error)
			}
			plan := genericPlan(t, db, sql, vars)
			assert.Contains(t, plan, profileEmailIndex, "%s analyzed=%v:\n%s", name, analyzed, plan)
			assert.Regexp(t, `Index Cond: .*email`, plan, "%s analyzed=%v:\n%s", name, analyzed, plan)
			assert.NotContains(t, plan, "Seq Scan", "%s analyzed=%v:\n%s", name, analyzed, plan)
		}
	}
}
