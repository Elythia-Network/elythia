package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// droppedIndexes4330 are the indexes 000157-000179 drop, with the definition
// a DB from TS (or, for the Elythia names, a DB Elythia created) has (#4330).
var droppedIndexes4330 = []struct {
	name, table, cols string
}{
	{"IDX_80ca6e6ef65fb9ef34ea8c90f4", "user", `("updatedAt")`},
	{"IDX_c8cc87bd0f2f4487d17c651fbf", "user", `("lastActiveDate")`},
	{"IDX_d5a1b83c7cab66f167e6888188", "user", `("isExplorable")`},
	{"IDX_fa99d777623947a5b05f394cae", "user", `(tags)`},
	{"IDX_d4ebdef929896d6dc4a3c5bb48", "note", `("threadId")`},
	{"IDX_f22169eb10657bded6d875ac8f", "note", `("channelId")`},
	{"IDX_a6f649630f55af3888e5a42919", "note", `("userId", "id" DESC)`},
	{"IDX_3b33dff77bb64b23c88151d23e", "drive_file", `("maybeSensitive")`},
	{"IDX_8bdcd3dd2bddb78014999a16ce", "drive_file", `("maybePorn")`},
	{"IDX_a7eba67f8b3fa27271e85d2e26", "drive_file", `("isSensitive")`},
	{"IDX_5108098457488634a4768e1d12", "following", `(notify)`},
	{"IDX_25b1dd384bec391b07b74b861c", "note_unread", `("isMentioned")`},
	{"IDX_29e8c1d579af54d4232939f994", "note_unread", `("noteUserId")`},
	{"IDX_6a57f051d82c6d4036c141e107", "note_unread", `("noteChannelId")`},
	{"IDX_89a29c9237b8c3b6b3cbb4cb30", "note_unread", `("isSpecified")`},
	{"IDX_3befe6f999c86aff06eb0257b4", "user_profile", `("enableWordMute")`},
	{"IDX_USERPROFILE_BIRTHDAY_DATE", "user_profile", `(get_birthday_date(birthday))`},
	{"IDX_note_reaction_userId", "note_reaction", `("userId")`},
	{"IDX_13761f64257f40c5636d0ff95e", "note_reaction", `("userId")`},
	{"IDX_following_followerId", "following", `("followerId")`},
	{"IDX_6516c5a6f3c015b4eed39978be", "following", `("followerId")`},
	{"IDX_drive_file_userId", "drive_file", `("userId")`},
	{"IDX_860fa6f6c7df5bb887249fba22", "drive_file", `("userId")`},
}

// keptLeadingColumns4330 are the columns whose lookups (including the
// foreign key lookups on delete) the dropped indexes served; a full (not
// partial) index starting with each must remain.
var keptLeadingColumns4330 = [][2]string{
	{"note_reaction", "userId"}, {"following", "followerId"},
	{"drive_file", "userId"}, {"note", "userId"}, {"user", "host"},
}

// fullIndexesLeadingWith counts the non-partial indexes on table whose first
// key column is col. 部分indexは外部キーの検索やほかの条件の問い合わせに
// 使えないことがあるので数えない。
func fullIndexesLeadingWith(t *testing.T, db *gorm.DB, table, col string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Raw(`
		SELECT count(*) FROM pg_index x
		JOIN pg_class tb ON tb.oid = x.indrelid
		JOIN pg_attribute a ON a.attrelid = tb.oid AND a.attnum = x.indkey[0]
		WHERE tb.relnamespace = to_regnamespace(current_schema())
		  AND tb.relname = ? AND a.attname = ? AND x.indpred IS NULL AND x.indisvalid`, table, col).Scan(&n).Error)
	return n
}

// TestMigration157to179_DropUnusedIndexes_TSBorn checks that on a DB from TS,
// which still has upstream's indexes, 000157-000179 drop all 23 and their
// down migrations make them again (#4330). The column and the function that
// only TS creates are added first, as TS has them.
func TestMigration157to179_DropUnusedIndexes_TSBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4330ts")
	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	for _, stmt := range []string{
		`ALTER TABLE "note_unread" ADD COLUMN "noteChannelId" varchar(32)`,
		`CREATE FUNCTION get_birthday_date(birthday text) RETURNS smallint AS $$ SELECT (SUBSTR(birthday, 6, 2)::smallint * 100) + SUBSTR(birthday, 9, 2)::smallint $$ LANGUAGE sql IMMUTABLE`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	// TS版から移ったDBの形にする。本家の複合indexがあり、000068が同じ定義の
	// Elythiaのindex(単独列の3本と複合の2本、followeeIdの単独)を落としている。
	// followeeIdの単独は今回落とすものに関わらないが、TS版の形を崩さないために
	// 本家の名前に置き換えておく。
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX "IDX_ad0c221b25672daf2df320a817" ON "note_reaction" ("userId", "noteId")`,
		`CREATE UNIQUE INDEX "IDX_307be5f1d1252e0388662acb96" ON "following" ("followerId", "followeeId")`,
		`CREATE INDEX "IDX_24e0042143a18157b234df186c" ON "following" ("followeeId")`,
		`DROP INDEX "IDX_note_reaction_userId_noteId"`,
		`DROP INDEX "IDX_following_followerId_followeeId"`,
		`DROP INDEX "IDX_following_followeeId"`,
		`DROP INDEX "IDX_note_reaction_userId"`,
		`DROP INDEX "IDX_following_followerId"`,
		`DROP INDEX "IDX_drive_file_userId"`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	elythiaNamed := map[string]bool{"IDX_note_reaction_userId": true, "IDX_following_followerId": true, "IDX_drive_file_userId": true}
	for _, ix := range droppedIndexes4330 {
		if elythiaNamed[ix.name] {
			continue
		}
		stmt := `CREATE INDEX IF NOT EXISTS "` + ix.name + `" ON "` + ix.table + `" ` + ix.cols
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	state := perfIndexState(t, db)
	for _, ix := range droppedIndexes4330 {
		if !elythiaNamed[ix.name] {
			require.Contains(t, state, ix.name, "前提の %s を作れていない", ix.name)
		}
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(179) }))
	state = perfIndexState(t, db)
	for _, ix := range droppedIndexes4330 {
		assert.NotContains(t, state, ix.name, "%s が残っている", ix.name)
	}
	for _, c := range keptLeadingColumns4330 {
		assert.Positive(t, fullIndexesLeadingWith(t, db, c[0], c[1]), "%s.%s で始まる全体の index が無くなった", c[0], c[1])
	}
	assert.True(t, state["IDX_724b311e6f883751f261ebe378"], "000083 の index が残っていない")

	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	state = perfIndexState(t, db)
	for _, ix := range droppedIndexes4330 {
		assert.True(t, state[ix.name], "down で %s が戻らない", ix.name)
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(179) }))
	state = perfIndexState(t, db)
	for _, ix := range droppedIndexes4330 {
		assert.NotContains(t, state, ix.name, "up → down → up で %s が残る", ix.name)
	}
}

// TestMigration157to179_DropUnusedIndexes_ElythiaBorn checks that on a DB
// Elythia created, 000157-000179 drop the three Elythia single column
// indexes, leave the lookups they served to composite indexes, and that down
// works even though the TS only column and function are missing (#4330).
func TestMigration157to179_DropUnusedIndexes_ElythiaBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4330eb")
	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	state := perfIndexState(t, db)
	for _, name := range []string{"IDX_note_reaction_userId", "IDX_following_followerId", "IDX_drive_file_userId"} {
		require.Contains(t, state, name, "前提の %s が無い", name)
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(179) }))
	state = perfIndexState(t, db)
	for _, ix := range droppedIndexes4330 {
		assert.NotContains(t, state, ix.name, "%s が残っている", ix.name)
	}
	for _, c := range keptLeadingColumns4330 {
		assert.Positive(t, fullIndexesLeadingWith(t, db, c[0], c[1]), "%s.%s で始まる全体の index が無くなった", c[0], c[1])
	}
	assert.True(t, state["IDX_724b311e6f883751f261ebe378"], "000083 の index が残っていない")

	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	state = perfIndexState(t, db)
	assert.NotContains(t, state, "IDX_6a57f051d82c6d4036c141e107", "列の無い DB で down が index を作った")
	assert.NotContains(t, state, "IDX_USERPROFILE_BIRTHDAY_DATE", "関数の無い DB で down が index を作った")
	assert.True(t, state["IDX_note_reaction_userId"], "down で IDX_note_reaction_userId が戻らない")
}
