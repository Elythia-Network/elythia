package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	driveUserHostIndex = "IDX_92779627994ac79277f070c91e"
	driveMD5Index      = "IDX_37bb9a1b4585f8a3beb24c62d6"
	tokenSessionIndex  = "IDX_bf3a053c07d9fb5d87317c56ee"
	pollUserHostIndex  = "IDX_7fa20a12319c7f6dc3aed98c0a"
	hashtagNameIndex   = "IDX_hashtag_name_prefix"
	hashtagLocalIndex  = "IDX_0c44bf4f680964145f2a68a341"
	hashtagRemoteIndex = "IDX_0b03cbcd7e6a7ce068efa8ecc2"
)

// requireIndexMigrationTSBorn checks the same migration as
// requireIndexMigration on a DB carried over from TS, where upstream's index
// already has the name: up -> down -> up must pass and never leave two indexes
// on col.
func requireIndexMigrationTSBorn(t *testing.T, suffix string, version uint, name, table, col string) {
	t.Helper()
	db, m := openPerfIndexSchema(t, suffix)
	require.NoError(t, runMigrate(func() error { return m.Migrate(version - 1) }))
	upstream := `CREATE INDEX "` + name + `" ON "` + table + `" ("` + col + `")`
	require.NoError(t, db.Exec(upstream).Error)
	oid := func() (n int64) {
		require.NoError(t, db.Raw(`SELECT to_regclass(?)::oid::bigint`, `"`+name+`"`).Scan(&n).Error)
		return n
	}
	before := oid()
	require.NoError(t, runMigrate(func() error { return m.Migrate(version) }))
	assert.Equal(t, before, oid(), "本家の%sを作り直した", name)
	assert.EqualValues(t, 1, indexesLeadingWith(t, db, table, col))

	require.NoError(t, runMigrate(func() error { return m.Steps(-1) }))
	assert.Zero(t, indexesLeadingWith(t, db, table, col))
	require.NoError(t, runMigrate(func() error { return m.Migrate(version) }))
	assert.True(t, perfIndexState(t, db)[name], "%sが無いか、INVALIDのまま", name)
	assert.EqualValues(t, 1, indexesLeadingWith(t, db, table, col))
}

// valuePlan returns the plan of sql for the given values.
func valuePlan(t *testing.T, db *gorm.DB, sql string, vars []any) string {
	t.Helper()
	rows, err := db.Statement.ConnPool.QueryContext(context.Background(), "EXPLAIN "+sql, vars...)
	require.NoError(t, err)
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		lines = append(lines, line)
	}
	require.NoError(t, rows.Err())
	return strings.Join(lines, "\n")
}

// requireAnalyzedIndexPlan is requireIndexPlan with statistics only: with
// defaults, two usable indexes can cost the same.
func requireAnalyzedIndexPlan(t *testing.T, db *gorm.DB, table, index, cond, sql string, vars []any) {
	t.Helper()
	require.NoError(t, db.Exec(`ANALYZE "`+table+`"`).Error)
	requireIndexPlan(t, db, table, index, cond, sql, vars)
}

func TestMigration212_DriveFileUserHostIndex(t *testing.T) {
	requireIndexMigration(t, "migrate212", 212, driveUserHostIndex, `.drive_file USING btree ("userHost")`)
	requireIndexMigrationTSBorn(t, "migrate212ts", 212, driveUserHostIndex, "drive_file", "userHost")
}

func TestMigration213_DriveFileMD5Index(t *testing.T) {
	requireIndexMigration(t, "migrate213", 213, driveMD5Index, `.drive_file USING btree (md5)`)
	requireIndexMigrationTSBorn(t, "migrate213ts", 213, driveMD5Index, "drive_file", "md5")
}

// Listing and deleting a host's files, and the upload-time lookup of an
// identical file, must not read every file of the table or of the user.
func TestDriveFileByHostAndMD5_UseIndexes(t *testing.T) {
	db, m := openPerfIndexSchema(t, "drivehostplan")
	require.NoError(t, runMigrate(m.Up))
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower") VALUES ('u1', 'u1', 'u1')`,
		// 1人が全ファイルの半分を持つ。残りは持ち主のいないリモートの添付。
		`INSERT INTO "drive_file" ("id", "userId", "userHost", "md5", "name", "type", "size", "url", "storedInternal")
			SELECT 'd' || lpad(i::text, 5, '0'), CASE WHEN i % 2 = 0 THEN 'u1' END,
				CASE WHEN i % 2 = 1 THEN 'h' || (i % 1000) END,
				md5((i / 4)::text), 'n', 'image/png', 1, 'https://local.example/' || i, true
			FROM generate_series(1, 20000) i`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}

	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		rows, err := NewDriveFileRepository(s).ListForAdmin("", "remote", "h501", "", "", "", 100)
		require.NoError(t, err)
		require.Len(t, rows, 20)
	})
	requireAnalyzedIndexPlan(t, db, "drive_file", driveUserHostIndex, "userHost", sql, vars)

	sql, vars = recordSQL(t, db, func(s *gorm.DB) {
		rows, err := NewDriveFileRepository(s).ListByHost("h501", "", 100)
		require.NoError(t, err)
		require.Len(t, rows, 20)
	})
	// idの順に区切って読むので、汎用の計画では、前のページの続きから主キーの順に
	// 読む方が選ばれる。それでも全ページを合わせて表を1回通すだけなので、ここでは
	// ファイルの少ないホストで索引を使うことを、実際の値での計画で確かめる。
	plan := valuePlan(t, db, sql, vars)
	assert.Contains(t, plan, driveUserHostIndex, plan)
	assert.Regexp(t, `Index Cond: .*userHost`, plan)

	var hash string
	require.NoError(t, db.Raw(`SELECT md5('2500')`).Scan(&hash).Error)
	sql, vars = recordSQL(t, db, func(s *gorm.DB) {
		f, err := NewDriveFileRepository(s).FindByMD5("u1", hash)
		require.NoError(t, err)
		require.Equal(t, "d10002", f.ID, "同じ中身のうち、本人のいちばん新しいもの")
	})
	requireAnalyzedIndexPlan(t, db, "drive_file", driveMD5Index, "md5", sql, vars)

	sql, vars = recordSQL(t, db, func(s *gorm.DB) {
		n, err := NewDriveFileRepository(s).DeleteByHost("h501")
		require.NoError(t, err)
		require.EqualValues(t, 20, n)
	})
	requireAnalyzedIndexPlan(t, db, "drive_file", driveUserHostIndex, "userHost", sql, vars)
}

func TestMigration214_AccessTokenSessionIndex(t *testing.T) {
	requireIndexMigration(t, "migrate214", 214, tokenSessionIndex, `.access_token USING btree (session)`)
	requireIndexMigrationTSBorn(t, "migrate214ts", 214, tokenSessionIndex, "access_token", "session")
}

// The app asks for the MiAuth result by session, and that must not read every
// issued token.
func TestFindAccessTokenBySession_UsesIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "tokensessionplan")
	require.NoError(t, runMigrate(m.Up))
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower") VALUES ('u1', 'u1', 'u1')`,
		`INSERT INTO "access_token" ("id", "token", "hash", "userId", "session")
			SELECT 't' || i, 'token' || i, 'hash' || i, 'u1', CASE WHEN i % 2 = 0 THEN 's' || i END
			FROM generate_series(1, 20000) i`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		tok, err := NewAuthSessionRepository(s).FindAccessTokenBySession("s1500")
		require.NoError(t, err)
		require.Equal(t, "t1500", tok.ID)
	})
	requireAnalyzedIndexPlan(t, db, "access_token", tokenSessionIndex, "session", sql, vars)
}

func TestMigration215_PollUserHostIndex(t *testing.T) {
	requireIndexMigration(t, "migrate215", 215, pollUserHostIndex, `.poll USING btree ("userHost")`)
	requireIndexMigrationTSBorn(t, "migrate215ts", 215, pollUserHostIndex, "poll", "userHost")
}

// Recommended polls are local ones, so the query must not read the remote
// polls that make up most of the table.
func TestListRecommendation_ReadsOnlyLocalPolls(t *testing.T) {
	db, m := openPerfIndexSchema(t, "pollrecommendplan")
	require.NoError(t, runMigrate(m.Up))
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower") VALUES ('u1', 'u1', 'u1'), ('u2', 'u2', 'u2')`,
		`INSERT INTO "note" ("id", "userId", "visibility")
			SELECT 'n' || lpad(i::text, 5, '0'), 'u1', 'public' FROM generate_series(1, 20000) i`,
		`INSERT INTO "poll" ("noteId", "choices", "votes", "multiple", "noteVisibility", "userId", "userHost")
			SELECT 'n' || lpad(i::text, 5, '0'), '{a,b}', '{0,0}', false, 'public', 'u1',
				CASE WHEN i % 1000 > 0 THEN 'h' || (i % 100) END
			FROM generate_series(1, 20000) i`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		ids, err := NewPollRepository(s).ListRecommendation("u2", nil, false, 3, 0)
		require.NoError(t, err)
		require.Equal(t, []string{"n20000", "n19000", "n18000"}, ids)
	})
	requireAnalyzedIndexPlan(t, db, "poll", pollUserHostIndex, "userHost", sql, vars)
}

func TestMigration216to218_HashtagIndexes(t *testing.T) {
	requireIndexMigration(t, "migrate216", 216, hashtagNameIndex, `.hashtag USING btree (name text_pattern_ops)`)
	requireIndexMigration(t, "migrate217", 217, hashtagLocalIndex,
		`.hashtag USING btree ("attachedLocalUsersCount") WHERE ("attachedLocalUsersCount" <> 0)`)
	requireIndexMigrationTSBorn(t, "migrate217ts", 217, hashtagLocalIndex, "hashtag", "attachedLocalUsersCount")
	requireIndexMigration(t, "migrate218", 218, hashtagRemoteIndex,
		`.hashtag USING btree ("attachedRemoteUsersCount") WHERE ("attachedRemoteUsersCount" <> 0)`)
	requireIndexMigrationTSBorn(t, "migrate218ts", 218, hashtagRemoteIndex, "hashtag", "attachedRemoteUsersCount")
}
