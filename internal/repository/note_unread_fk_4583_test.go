package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// noteUnreadFKs lists the foreign keys of note_unread as "column:delete rule".
func noteUnreadFKs(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var out []string
	require.NoError(t, db.Raw(`
		SELECT a.attname || ':' || c.confdeltype::text
		FROM pg_constraint c
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
		WHERE c.conrelid = to_regclass('"note_unread"') AND c.contype = 'f'
		ORDER BY 1`).Scan(&out).Error)
	return out
}

// Deleting a user must not look note_unread up by noteUserId, a column without
// an index: 000219 drops the foreign key, which upstream does not have (#4583).
func TestMigration219_DropNoteUnreadNoteUserFK(t *testing.T) {
	withFK := []string{"noteId:c", "noteUserId:c", "userId:c"}
	withoutFK := []string{"noteId:c", "userId:c"}

	db, m := openPerfIndexSchema(t, "migrate219")
	require.NoError(t, runMigrate(func() error { return m.Migrate(218) }))
	require.Equal(t, withFK, noteUnreadFKs(t, db))
	require.NoError(t, runMigrate(func() error { return m.Migrate(219) }))
	assert.Equal(t, withoutFK, noteUnreadFKs(t, db))

	// 著者を消すと、ノートを通じて未読の行も消える。ほかの著者の行は残る。
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower")
			SELECT 'u' || i, 'u' || i, 'u' || i FROM generate_series(1, 3) i`,
		`INSERT INTO "note" ("id", "userId", "visibility") VALUES ('n1', 'u1', 'specified'), ('n2', 'u2', 'specified')`,
		`INSERT INTO "note_unread" ("id", "userId", "noteId", "noteUserId", "isSpecified")
			VALUES ('a', 'u3', 'n1', 'u1', true), ('b', 'u3', 'n2', 'u2', true)`,
		`DELETE FROM "user" WHERE "id" = 'u1'`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	var left []string
	require.NoError(t, db.Raw(`SELECT "id" FROM "note_unread"`).Scan(&left).Error)
	assert.Equal(t, []string{"b"}, left)

	require.NoError(t, runMigrate(func() error { return m.Steps(-1) }))
	assert.Equal(t, withFK, noteUnreadFKs(t, db))
	require.NoError(t, runMigrate(func() error { return m.Migrate(219) }))
	assert.Equal(t, withoutFK, noteUnreadFKs(t, db))
}

// On a DB carried over from TS the constraint never existed, so neither up nor
// down adds it.
func TestMigration219_TSBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate219ts")
	require.NoError(t, runMigrate(func() error { return m.Migrate(218) }))
	require.NoError(t, db.Exec(`ALTER TABLE "note_unread"
		DROP CONSTRAINT "note_unread_noteUserId_fkey", ADD COLUMN "noteChannelId" varchar(32)`).Error)
	want := []string{"noteId:c", "userId:c"}
	require.NoError(t, runMigrate(func() error { return m.Migrate(219) }))
	assert.Equal(t, want, noteUnreadFKs(t, db))
	require.NoError(t, runMigrate(func() error { return m.Steps(-1) }))
	assert.Equal(t, want, noteUnreadFKs(t, db))
	require.NoError(t, runMigrate(func() error { return m.Migrate(219) }))
	assert.Equal(t, want, noteUnreadFKs(t, db))
}
