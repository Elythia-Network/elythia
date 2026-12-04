package repository

import (
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var (
	// nonemptyIndexes4331 are the partial GIN indexes 000181-000184 create.
	nonemptyIndexes4331 = map[string]string{
		"IDX_note_fileIds_nonempty":        `.note USING gin ("fileIds") WHERE (cardinality("fileIds") > 0)`,
		"IDX_note_mentions_nonempty":       `.note USING gin (mentions) WHERE (cardinality(mentions) > 0)`,
		"IDX_note_tags_nonempty":           `.note USING gin (tags) WHERE (cardinality(tags) > 0)`,
		"IDX_note_visibleUserIds_nonempty": `.note USING gin ("visibleUserIds") WHERE (cardinality("visibleUserIds") > 0)`,
	}
	// fullGINIndexes4331 are the whole-table GIN indexes 000185-000191 drop,
	// under Elythia's names and upstream's.
	fullGINIndexes4331 = []struct{ name, col string }{
		{"IDX_note_fileIds", "fileIds"}, {"IDX_NOTE_FILE_IDS", "fileIds"},
		{"IDX_note_mentions", "mentions"}, {"IDX_NOTE_MENTIONS", "mentions"},
		{"IDX_note_tags", "tags"}, {"IDX_NOTE_TAGS", "tags"},
		{"IDX_NOTE_VISIBLE_USER_IDS", "visibleUserIds"},
	}
)

// noteFillfactor returns the fillfactor storage parameter of note, or "".
func noteFillfactor(t *testing.T, db *gorm.DB) string {
	t.Helper()
	var opts []string
	require.NoError(t, db.Raw(`
		SELECT unnest(c.reloptions) FROM pg_class c
		WHERE c.relnamespace = to_regnamespace(current_schema()) AND c.relname = 'note'`).Scan(&opts).Error)
	for _, o := range opts {
		if len(o) > len("fillfactor=") && o[:len("fillfactor=")] == "fillfactor=" {
			return o[len("fillfactor="):]
		}
	}
	return ""
}

// checkMigrated4331 asserts the state after 000180-000191.
func checkMigrated4331(t *testing.T, db *gorm.DB) {
	t.Helper()
	state := perfIndexState(t, db)
	for name, def := range nonemptyIndexes4331 {
		require.True(t, state[name], "%s が無いか INVALID", name)
		var got string
		require.NoError(t, db.Raw(`
			SELECT pg_get_indexdef(c.oid) FROM pg_class c
			WHERE c.relnamespace = to_regnamespace(current_schema()) AND c.relname = ?`, name).Scan(&got).Error)
		assert.Contains(t, got, def, name)
	}
	for _, ix := range fullGINIndexes4331 {
		assert.NotContains(t, state, ix.name, "%s が残っている", ix.name)
	}
	assert.Equal(t, "90", noteFillfactor(t, db))
}

// TestMigration180to191_ElythiaBorn checks 000180-000191 on a DB Elythia
// created: note gets fillfactor 90, the four array columns get partial GIN
// indexes and lose the whole-table ones, and down restores both (#4331).
func TestMigration180to191_ElythiaBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4331eb")
	require.NoError(t, runMigrate(func() error { return m.Migrate(179) }))
	state := perfIndexState(t, db)
	for _, name := range []string{"IDX_note_fileIds", "IDX_note_mentions", "IDX_note_tags", "IDX_NOTE_VISIBLE_USER_IDS"} {
		require.True(t, state[name], "前提の %s が無い", name)
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	checkMigrated4331(t, db)

	require.NoError(t, runMigrate(func() error { return m.Migrate(179) }))
	state = perfIndexState(t, db)
	for name := range nonemptyIndexes4331 {
		assert.NotContains(t, state, name, "down が %s を落としていない", name)
	}
	for _, name := range []string{"IDX_note_fileIds", "IDX_note_mentions", "IDX_note_tags", "IDX_NOTE_VISIBLE_USER_IDS"} {
		assert.True(t, state[name], "down で %s が戻らない", name)
	}
	assert.Empty(t, noteFillfactor(t, db), "down で fillfactor が戻らない")

	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	checkMigrated4331(t, db)
}

// TestMigration180to191_TSBorn checks that on a DB from TS, where 000068 left
// upstream's names for the whole-table GIN indexes, 000185-000191 drop them
// too (#4331).
func TestMigration180to191_TSBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4331ts")
	require.NoError(t, runMigrate(func() error { return m.Migrate(179) }))
	for _, stmt := range []string{
		`DROP INDEX "IDX_note_fileIds"`, `DROP INDEX "IDX_note_mentions"`, `DROP INDEX "IDX_note_tags"`,
		`CREATE INDEX "IDX_NOTE_FILE_IDS" ON "note" USING gin ("fileIds")`,
		`CREATE INDEX "IDX_NOTE_MENTIONS" ON "note" USING gin ("mentions")`,
		`CREATE INDEX "IDX_NOTE_TAGS" ON "note" USING gin ("tags")`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	require.NoError(t, runMigrate(func() error { return m.Migrate(191) }))
	checkMigrated4331(t, db)
}

// TestNoteArrayQueries_UsePartialIndexes checks that every query filtering
// note by an array column reads note through the partial GIN index of
// 000181-000184 by the @> condition, also under a generic plan, on the latest
// schema (#4331).
func TestNoteArrayQueries_UsePartialIndexes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		indexes []string
		want    string
		run     func(*gorm.DB) error
	}{
		{"mentions", []string{"IDX_note_mentions_nonempty", "IDX_note_visibleUserIds_nonempty"}, "mentions", func(s *gorm.DB) error {
			_, err := NewNoteRepository(s).ListMentions("u1", "", false, 10, "", "", false)
			return err
		}},
		{"tags", []string{"IDX_note_tags_nonempty"}, "tags", func(s *gorm.DB) error {
			_, err := NewNoteRepository(s).SearchByTag([][]string{{"a", "b"}, {"c"}}, "", 10, "", "", model.NoteSearchTagFilter{})
			return err
		}},
		{"fileid", []string{"IDX_note_fileIds_nonempty"}, `"fileIds"`, func(s *gorm.DB) error {
			_, err := NewNoteRepository(s).ListByFileID("f1", "", "", 10)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m := openPerfIndexSchema(t, "arr4331"+tc.name)
			// 最新まで当てる。後のmigrationが部分indexを落としたり作り替えたりしたら落とす。
			require.NoError(t, runMigrate(m.Up))
			// noteの索引をこのテストの対象の部分indexだけにする(主キーも外す)。
			keepOnlyIndexes(t, db, "note", tc.indexes)

			sql, vars := recordSQL(t, db, func(s *gorm.DB) { require.NoError(t, tc.run(s)) })
			require.Contains(t, sql, tc.want, "SQL を拾えていない")
			plan := genericPlan(t, db, sql, vars)
			for _, ix := range tc.indexes {
				assert.Contains(t, plan, ix, "%s が使われない:\n%s", ix, plan)
			}
			// indexを条件なしで全部読む形ではなく、@>の条件で引いていること。
			assert.Regexp(t, `Index Cond: .*@>`, plan, "index を @> の条件で引いていない:\n%s", plan)
			assert.NotRegexp(t, `Seq Scan on note\b`, plan, "note を全部読む:\n%s", plan)
		})
	}
}

// TestOrphanRemoteAttachments_UsesPartialIndex checks that the cleanup of
// remote attachments no note refers to reads note through the partial GIN
// index of 000181, also under a generic plan (#4331).
func TestOrphanRemoteAttachments_UsesPartialIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "arr4331orphan")
	require.NoError(t, runMigrate(m.Up))
	keepOnlyIndexes(t, db, "note", []string{"IDX_note_fileIds_nonempty"})
	// ListOrphanRemoteAttachmentCandidatesはRaw().Scan()で、recordSQLのログの
	// 差し替えではSQLを拾えないので、絞り込みの本体の定数から同じ形の文を組む。
	require.Equal(t, 1, strings.Count(orphanRemoteAttachmentWhere, "?"), "絞り込みの定数の bind の数が変わった。$1 への置き換えを直す")
	sql := strings.NewReplacer("?", "$1").Replace(`SELECT id FROM "drive_file" WHERE `+orphanRemoteAttachmentWhere) +
		` AND id > $2 ORDER BY id LIMIT $3`
	plan := genericPlan(t, db, sql, []interface{}{"zzzzzzzzzzzzzzzz", "", 10})
	assert.Contains(t, plan, "IDX_note_fileIds_nonempty", "掃除で部分indexが使われない:\n%s", plan)
	assert.Regexp(t, `Index Cond: .*@>`, plan, "index を @> の条件で引いていない:\n%s", plan)
	assert.NotRegexp(t, `Seq Scan on note\b`, plan, "掃除がnoteを全部読む:\n%s", plan)
}

// keepOnlyIndexes is keepOnlyIndex for several indexes to keep.
func keepOnlyIndexes(t *testing.T, db *gorm.DB, table string, keep []string) {
	t.Helper()
	var others []struct {
		Index      string
		Constraint *string
	}
	require.NoError(t, db.Raw(`
		SELECT ic.relname AS index, con.conname AS constraint
		FROM pg_index x
		JOIN pg_class ic ON ic.oid = x.indexrelid
		JOIN pg_class tc ON tc.oid = x.indrelid
		LEFT JOIN pg_constraint con ON con.conindid = x.indexrelid AND con.conrelid = tc.oid
		WHERE tc.relnamespace = to_regnamespace(current_schema())
		  AND tc.relname = ? AND ic.relname NOT IN ?`, table, keep).Scan(&others).Error)
	require.NotEmpty(t, others, "外す index を拾えていない")
	for _, o := range others {
		stmt := `DROP INDEX "` + o.Index + `"`
		if o.Constraint != nil {
			// 主キーは他の表のFKが参照しているので、FKごと外す(専用のschemaなので構わない)。
			stmt = `ALTER TABLE "` + table + `" DROP CONSTRAINT "` + *o.Constraint + `" CASCADE`
		}
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
}
