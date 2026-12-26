package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An antenna keeps one unread mark however many notes arrive, and clearing it
// touches only the antenna that was read (#4583).
func TestAntennaUnreadRepository(t *testing.T) {
	repo := NewAntennaUnreadRepository(testDB)
	owner := insertTestUser(t, "au_owner", "auowner")
	defer cleanupUser(t, owner.ID)
	for _, id := range []string{"au_a1", "au_a2"} {
		require.NoError(t, testDB.Create(newTestAntenna(id, owner.ID, id)).Error)
		defer cleanupAntenna(t, id)
	}
	marks := func() []string {
		var ids []string
		require.NoError(t, testDB.Raw(`SELECT "antennaId" FROM "antenna_unread" WHERE "userId" = ? ORDER BY 1`, owner.ID).Scan(&ids).Error)
		return ids
	}
	requireUnread := func(want bool) {
		t.Helper()
		has, err := repo.HasAnyByUser(owner.ID)
		require.NoError(t, err)
		require.Equal(t, want, has)
	}

	requireUnread(false)
	for range 3 {
		require.NoError(t, repo.MarkUnread(owner.ID, "au_a1"))
	}
	require.NoError(t, repo.MarkUnread(owner.ID, "au_a2"))
	assert.Equal(t, []string{"au_a1", "au_a2"}, marks())
	requireUnread(true)

	require.NoError(t, repo.DeleteByAntennaUser("someone_else", "au_a1"))
	assert.Equal(t, []string{"au_a1", "au_a2"}, marks())
	require.NoError(t, repo.DeleteByAntennaUser(owner.ID, "au_a1"))
	assert.Equal(t, []string{"au_a2"}, marks())
	requireUnread(true)

	// アンテナを消すと印も消える。残ると、開けないアンテナの未読が消せない。
	cleanupAntenna(t, "au_a2")
	assert.Empty(t, marks())
	requireUnread(false)
}

// A note that arrives while the owner's read is still committing must leave
// the antenna unread, not be skipped because the old mark is still visible.
func TestAntennaUnread_MarkDuringRead(t *testing.T) {
	owner := insertTestUser(t, "au_race", "aurace")
	defer cleanupUser(t, owner.ID)
	require.NoError(t, testDB.Create(newTestAntenna("au_race_a", owner.ID, "a")).Error)
	defer cleanupAntenna(t, "au_race_a")
	repo := NewAntennaUnreadRepository(testDB)
	require.NoError(t, repo.MarkUnread(owner.ID, "au_race_a"))

	read := testDB.Begin()
	require.NoError(t, read.Error)
	defer read.Rollback()
	var pid int
	require.NoError(t, read.Raw(`SELECT pg_backend_pid()`).Scan(&pid).Error)
	require.NoError(t, NewAntennaUnreadRepository(read).DeleteByAntennaUser(owner.ID, "au_race_a"))

	marked := make(chan error, 1)
	go func() { marked <- repo.MarkUnread(owner.ID, "au_race_a") }()
	assert.Eventually(t, func() bool {
		var waiting int64
		err := testDB.Raw(`SELECT count(*) FROM pg_stat_activity WHERE ? = ANY (pg_blocking_pids(pid))`, pid).Scan(&waiting).Error
		return err == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond, "既読の確定を待っていない")
	require.NoError(t, read.Commit().Error)
	require.NoError(t, <-marked)

	has, err := repo.HasAnyByUser(owner.ID)
	require.NoError(t, err)
	assert.True(t, has, "既読と重なって届いたノートの未読が付かない")
}

// 000220 and 000221 turn the per-note rows into one mark per antenna and empty
// the old table, and up -> down -> up passes with rows in either table.
func TestMigration220to221_AntennaUnread(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate220")
	require.NoError(t, runMigrate(func() error { return m.Migrate(219) }))
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower") VALUES ('u1', 'u1', 'u1'), ('u2', 'u2', 'u2')`,
		`INSERT INTO "note" ("id", "userId", "visibility") SELECT 'n' || i, 'u1', 'public' FROM generate_series(1, 100) i`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	for id, owner := range map[string]string{"a1": "u1", "a2": "u1", "a3": "u2"} {
		require.NoError(t, db.Create(newTestAntenna(id, owner, id)).Error)
	}
	// a2は読み終えている。
	seed := `INSERT INTO "antenna_note_unread" ("id", "antennaId", "noteId", "userId")
		SELECT a.id || n.id, a.id, n.id, a."userId" FROM "antenna" a, "note" n WHERE a.id <> 'a2'`
	require.NoError(t, db.Exec(seed).Error)
	marks := func() (out []string) {
		require.NoError(t, db.Raw(`SELECT "antennaId" || ':' || "userId" FROM "antenna_unread" ORDER BY 1`).Scan(&out).Error)
		return out
	}
	oldRows := func() (n int64) {
		require.NoError(t, db.Raw(`SELECT count(*) FROM "antenna_note_unread"`).Scan(&n).Error)
		return n
	}
	want := []string{"a1:u1", "a3:u2"}

	require.NoError(t, runMigrate(func() error { return m.Migrate(221) }))
	assert.Equal(t, want, marks())
	assert.Zero(t, oldRows())

	// 1段だけ戻すと、印のある表に、元の表の行がまた足される。流し直しても落ちない。
	require.NoError(t, runMigrate(func() error { return m.Steps(-1) }))
	assert.Equal(t, want, marks())
	require.NoError(t, db.Exec(seed).Error)
	require.NoError(t, runMigrate(func() error { return m.Migrate(221) }))
	assert.Equal(t, want, marks())

	// 前の版へ戻しているあいだに付いた未読も、次のupで移る。
	require.NoError(t, runMigrate(func() error { return m.Migrate(219) }))
	var left bool
	require.NoError(t, db.Raw(`SELECT to_regclass('"antenna_unread"') IS NOT NULL`).Scan(&left).Error)
	assert.False(t, left)
	require.NoError(t, db.Exec(seed).Error)
	require.NoError(t, runMigrate(func() error { return m.Migrate(221) }))
	assert.Equal(t, want, marks())
	assert.Zero(t, oldRows())
}
