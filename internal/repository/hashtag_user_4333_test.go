package repository

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// hashtagUserRows returns hashtag_user as "name/kind/userId/local" strings.
func hashtagUserRows(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		HashtagName string `gorm:"column:hashtagName"`
		Kind        int
		UserID      string `gorm:"column:userId"`
		IsLocal     bool   `gorm:"column:isLocal"`
	}
	require.NoError(t, db.Raw(`SELECT "hashtagName", "kind", "userId", "isLocal" FROM "hashtag_user"`).Scan(&rows).Error)
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprintf("%s/%d/%s/%t", r.HashtagName, r.Kind, r.UserID, r.IsLocal)
	}
	return out
}

// seedHashtagArrays4333 inserts hashtag rows holding users only in the
// arrays, as before 000192.
func seedHashtagArrays4333(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Exec(`INSERT INTO "hashtag" (id, name,
		"mentionedUserIds", "mentionedLocalUserIds", "mentionedRemoteUserIds",
		"attachedUserIds", "attachedLocalUserIds", "attachedRemoteUserIds") VALUES
		('h1', 'tag1', '{lu,ru,lu}', '{lu}', '{ru}', '{lu}', '{lu}', '{}'),
		('h2', 'tag2', '{ru2,NULL}', '{NULL}', '{ru2}', '{ra}', '{NULL}', '{ra}'),
		('h3', 'empty', '{}', '{}', '{}', '{}', '{}', '{}')`).Error)
}

var wantHashtagUsers4333 = []string{
	"tag1/0/lu/true", "tag1/0/ru/false", "tag1/1/lu/true",
	"tag2/0/ru2/false", "tag2/1/ra/false",
}

// checkHashtagUserMigrated asserts the state after 000192: the users of the
// arrays are in hashtag_user (duplicates and NULLs dropped, local or remote
// as the *Local* arrays said) and the arrays are untouched.
func checkHashtagUserMigrated(t *testing.T, db *gorm.DB) {
	t.Helper()
	assert.ElementsMatch(t, wantHashtagUsers4333, hashtagUserRows(t, db))
	var arr string
	require.NoError(t, db.Raw(`SELECT "mentionedUserIds"::text FROM "hashtag" WHERE name = 'tag1'`).Scan(&arr).Error)
	assert.Equal(t, "{lu,ru,lu}", arr, "配列は書き換えない")
}

// TestMigration192_HashtagUser_ElythiaBorn checks that 000192 moves the
// users kept in hashtag's arrays to hashtag_user, that down drops the table,
// and that up again rebuilds it from the untouched arrays (#4333).
func TestMigration192_HashtagUser_ElythiaBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4333eb")
	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	seedHashtagArrays4333(t, db)

	require.NoError(t, runMigrate(func() error { return m.Migrate(192) }))
	checkHashtagUserMigrated(t, db)

	require.NoError(t, db.Exec(`DELETE FROM "hashtag" WHERE name = 'tag1'`).Error)
	assert.ElementsMatch(t, []string{"tag2/0/ru2/false", "tag2/1/ra/false"}, hashtagUserRows(t, db), "行を消すと一覧も消える")
	require.NoError(t, db.Exec(`INSERT INTO "hashtag" (id, name, "mentionedUserIds", "mentionedLocalUserIds", "attachedUserIds", "attachedLocalUserIds")
		VALUES ('h1', 'tag1', '{lu,ru,lu}', '{lu}', '{lu}', '{lu}')`).Error)
	err := db.Exec(`INSERT INTO "hashtag_user" ("hashtagName", "kind", "userId", "isLocal") VALUES ('nosuchtag', 0, 'u', true)`).Error
	assert.Error(t, err, "無いタグの一覧は入れられない")

	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	var exists bool
	require.NoError(t, db.Raw(`SELECT to_regclass('hashtag_user') IS NOT NULL`).Scan(&exists).Error)
	assert.False(t, exists, "down で表が消えていない")

	require.NoError(t, db.Exec(`DELETE FROM "hashtag" WHERE name = 'tag1'`).Error)
	require.NoError(t, db.Exec(`INSERT INTO "hashtag" (id, name, "mentionedUserIds", "mentionedLocalUserIds", "mentionedRemoteUserIds", "attachedUserIds", "attachedLocalUserIds")
		VALUES ('h1', 'tag1', '{lu,ru,lu}', '{lu}', '{ru}', '{lu}', '{lu}')`).Error)
	require.NoError(t, runMigrate(func() error { return m.Migrate(192) }))
	checkHashtagUserMigrated(t, db)
}

// TestMigration192_HashtagUser_Reapply checks that 000192 can run again on
// the same schema, as testutil re-applies a migration whose content changed.
func TestMigration192_HashtagUser_Reapply(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4333re")
	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	seedHashtagArrays4333(t, db)
	require.NoError(t, runMigrate(func() error { return m.Migrate(192) }))
	up, err := os.ReadFile("../../migration/000192_hashtag_user.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(up)).Error, "000192 を流し直せない")
	checkHashtagUserMigrated(t, db)
	var fks int64
	require.NoError(t, db.Raw(`SELECT count(*) FROM pg_constraint WHERE conrelid = to_regclass('hashtag_user') AND contype = 'f'`).Scan(&fks).Error)
	assert.Equal(t, int64(1), fks, "外部キーが重なった")
}

// TestMigration192_HashtagUser_TSBorn checks 000192 on the shape of a DB
// moved from the TS version, where hashtag.name is unique through upstream's
// index instead of IDX_hashtag_name (000068 drops Elythia's duplicate).
func TestMigration192_HashtagUser_TSBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4333ts")
	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	require.NoError(t, db.Exec(`CREATE UNIQUE INDEX "IDX_347fec870eafea7b26c8a73bac" ON "hashtag" ("name")`).Error)
	require.NoError(t, db.Exec(`DROP INDEX "IDX_hashtag_name"`).Error)
	seedHashtagArrays4333(t, db)

	require.NoError(t, runMigrate(func() error { return m.Migrate(192) }))
	checkHashtagUserMigrated(t, db)
}

// TestHashtagRepository_RecordMention_ConcurrentSameTag records the same tag
// from many goroutines, each user twice, and checks that every user is
// counted once and the counts match the list (#4333).
func TestHashtagRepository_RecordMention_ConcurrentSameTag(t *testing.T) {
	repo := NewHashtagRepository(testDB)
	cleanupHashtag(t, "#htconc")
	const users = 8
	var wg sync.WaitGroup
	errs := make(chan error, users*2)
	for i := 0; i < users*2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			u := i % users
			errs <- repo.RecordMention(fmt.Sprintf("h_ht_conc_%d", i), "#htconc", fmt.Sprintf("u_ht_conc_%d", u), u%2 == 0)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	got := findHashtagWithUsers(t, repo, "#htconc")
	assert.Equal(t, users, got.MentionedUsersCount)
	assert.Equal(t, users/2, got.MentionedLocalUsersCount)
	assert.Equal(t, users/2, got.MentionedRemoteUsersCount)
	assert.Len(t, got.MentionedUserIds, users)
	assert.Len(t, got.MentionedLocalUserIds, users/2)
}

// TestHashtagRepository_RecordDetach_RemoteUser checks that detaching a
// remote user decrements the remote count, not the local one.
func TestHashtagRepository_RecordDetach_RemoteUser(t *testing.T) {
	repo := NewHashtagRepository(testDB)
	cleanupHashtag(t, "#htdetachr")
	require.NoError(t, repo.RecordAttach("h_ht_dr", "#htdetachr", "u_ht_dr_l", true))
	require.NoError(t, repo.RecordAttach("h_ht_dr", "#htdetachr", "u_ht_dr_r", false))
	require.NoError(t, repo.RecordDetach("#htdetachr", "u_ht_dr_r", false))
	got := findHashtagWithUsers(t, repo, "#htdetachr")
	assert.Equal(t, 1, got.AttachedUsersCount)
	assert.Equal(t, 1, got.AttachedLocalUsersCount)
	assert.Equal(t, 0, got.AttachedRemoteUsersCount)
	assert.Equal(t, []string{"u_ht_dr_l"}, []string(got.AttachedUserIds))
}

// TestHashtagUser_RollbackSQLInDoc runs the SQL docs/migration-from-ts.md
// gives for rebuilding hashtag's arrays from hashtag_user before going back
// to the TS version, and checks the arrays it writes (#4333).
func TestHashtagUser_RollbackSQLInDoc(t *testing.T) {
	body, err := os.ReadFile("../../docs/migration-from-ts.md")
	require.NoError(t, err)
	doc := string(body)
	i := strings.Index(doc, "`000192` の後にハッシュタグを使う")
	require.GreaterOrEqual(t, i, 0, "docs/migration-from-ts.md に #4333 の項目が無い")
	start := strings.Index(doc[i:], "```sql\n")
	require.GreaterOrEqual(t, start, 0, "#4333 の項目に SQL が無い")
	sqlText := doc[i+start+len("```sql\n"):]
	sqlText = sqlText[:strings.Index(sqlText, "```")]
	require.Contains(t, sqlText, `UPDATE "hashtag"`)

	repo := NewHashtagRepository(testDB)
	cleanupHashtag(t, "#htroll")
	require.NoError(t, repo.RecordMention("h_ht_roll", "#htroll", "u_ht_roll_l", true))
	require.NoError(t, repo.RecordMention("h_ht_roll", "#htroll", "u_ht_roll_r", false))
	require.NoError(t, repo.RecordAttach("h_ht_roll", "#htroll", "u_ht_roll_a", false))

	tx := testDB.Begin()
	defer tx.Rollback()
	// 文書の SQL は全行を書き直すので、他のテストの行に触れないよう、このタグだけに絞って流す。
	require.NoError(t, tx.Exec(strings.TrimSuffix(strings.TrimSpace(sqlText), ";")+` WHERE h.name = ?`, "#htroll").Error)
	var got struct {
		M  string `gorm:"column:m"`
		ML string `gorm:"column:ml"`
		MR string `gorm:"column:mr"`
		A  string `gorm:"column:a"`
		AL string `gorm:"column:al"`
		AR string `gorm:"column:ar"`
	}
	require.NoError(t, tx.Raw(`SELECT
		ARRAY(SELECT unnest("mentionedUserIds") ORDER BY 1)::text AS m,
		"mentionedLocalUserIds"::text AS ml, "mentionedRemoteUserIds"::text AS mr,
		"attachedUserIds"::text AS a, "attachedLocalUserIds"::text AS al, "attachedRemoteUserIds"::text AS ar
		FROM "hashtag" WHERE name = ?`, "#htroll").Scan(&got).Error)
	assert.Equal(t, "{u_ht_roll_l,u_ht_roll_r}", got.M)
	assert.Equal(t, "{u_ht_roll_l}", got.ML)
	assert.Equal(t, "{u_ht_roll_r}", got.MR)
	assert.Equal(t, "{u_ht_roll_a}", got.A)
	assert.Equal(t, "{}", got.AL)
	assert.Equal(t, "{u_ht_roll_a}", got.AR)
}
