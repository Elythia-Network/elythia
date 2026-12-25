package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const verifyCodeIndex = "IDX_user_profile_emailVerifyCode"

// 000204 adds the partial index and its down removes only that.
func TestMigration204_EmailVerifyCodeIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate204")
	require.NoError(t, runMigrate(func() error { return m.Migrate(203) }))
	before := perfIndexState(t, db)
	require.NotContains(t, before, verifyCodeIndex)

	require.NoError(t, runMigrate(func() error { return m.Migrate(204) }))
	require.True(t, perfIndexState(t, db)[verifyCodeIndex], "the index must exist and be valid")

	require.NoError(t, runMigrate(func() error { return m.Migrate(203) }))
	assert.Equal(t, before, perfIndexState(t, db))
}

// The confirmation endpoint takes the code from anyone, so the lookup must not
// read the whole table, also under a generic plan.
//
// 主キーは残す。ORDER BY "userId" LIMIT 1 が付くので、主キーの順に読みながら
// 絞る plan が選ばれないことも確かめる。
func TestFindProfileByVerifyCode_UsesIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "verifycodeplan")
	require.NoError(t, runMigrate(m.Up))
	require.NoError(t, db.Exec(`INSERT INTO "user" ("id", "username", "usernameLower")
		SELECT 'u' || i, 'u' || i, 'u' || i FROM generate_series(1, 5000) i`).Error)
	require.NoError(t, db.Exec(`INSERT INTO "user_profile" ("userId", "emailVerifyCode")
		SELECT 'u' || i, CASE WHEN i % 500 = 0 THEN 'code' || i END FROM generate_series(1, 5000) i`).Error)

	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		p, err := NewUserRepository(s).FindProfileByVerifyCode("code1500")
		require.NoError(t, err)
		require.Equal(t, "u1500", p.UserID)
	})
	require.Contains(t, sql, `"emailVerifyCode"`)
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			require.NoError(t, db.Exec(`ANALYZE "user_profile"`).Error)
		}
		plan := genericPlan(t, db, sql, vars)
		assert.Contains(t, plan, verifyCodeIndex, "analyzed=%v:\n%s", analyzed, plan)
		assert.Regexp(t, `Index Cond: .*emailVerifyCode`, plan, "analyzed=%v:\n%s", analyzed, plan)
		assert.NotContains(t, plan, "Seq Scan", "analyzed=%v:\n%s", analyzed, plan)
	}
}
