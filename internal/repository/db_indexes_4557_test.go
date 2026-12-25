package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const chatURIIndex = "IDX_chat_message_uri"

// requireIndexMigration checks that the up migration of version creates the
// named index, valid and with the given definition, and that its down removes
// only that index.
func requireIndexMigration(t *testing.T, suffix string, version uint, name, def string) {
	t.Helper()
	db, m := openPerfIndexSchema(t, suffix)
	require.NoError(t, runMigrate(func() error { return m.Migrate(version) }))
	after := perfIndexState(t, db)
	require.True(t, after[name], "%sが無いか、INVALIDのまま", name)
	var got string
	require.NoError(t, db.Raw(`
		SELECT pg_get_indexdef(c.oid) FROM pg_class c
		WHERE c.relnamespace = to_regnamespace(current_schema()) AND c.relname = ?`, name).Scan(&got).Error)
	assert.Contains(t, got, def)

	require.NoError(t, runMigrate(func() error { return m.Steps(-1) }))
	delete(after, name)
	assert.Equal(t, after, perfIndexState(t, db), "downが%sだけを落としていない", name)
}

// requireIndexPlan checks that sql reads its table through index with the
// given column in the index condition, under a generic plan, before and after
// ANALYZE.
func requireIndexPlan(t *testing.T, db *gorm.DB, table, index, cond, sql string, vars []any) {
	t.Helper()
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			require.NoError(t, db.Exec(`ANALYZE "`+table+`"`).Error)
		}
		plan := genericPlan(t, db, sql, vars)
		assert.Contains(t, plan, index, "analyzed=%v:\n%s", analyzed, plan)
		assert.Regexp(t, `Index Cond: .*`+cond, plan, "analyzed=%v:\n%s", analyzed, plan)
		assert.NotRegexp(t, `Seq Scan on "?`+table+`\b`, plan, "analyzed=%v:\n%s", analyzed, plan)
	}
}

// seedChatRooms inserts users u1..u50, rooms r1..r20 owned by u1..u20, and
// messages m00001..m20000: DMs on the odd rows, room messages on the even
// ones. Every tenth message came from a remote server.
func seedChatRooms(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower")
			SELECT 'u' || i, 'u' || i, 'u' || i FROM generate_series(1, 50) i`,
		`INSERT INTO "chat_room" ("id", "name", "ownerId")
			SELECT 'r' || i, 'r', 'u' || i FROM generate_series(1, 20) i`,
		`INSERT INTO "chat_message" ("id", "fromUserId", "toUserId", "toRoomId", "uri")
			SELECT 'm' || lpad(i::text, 5, '0'), 'u' || (i % 50 + 1),
				CASE WHEN i % 2 = 1 THEN 'u' || (i / 50 % 50 + 1) END,
				CASE WHEN i % 2 = 0 THEN 'r' || (i / 2 % 20 + 1) END,
				CASE WHEN i % 10 = 0 THEN 'https://remote.example/m/' || i END
			FROM generate_series(1, 20000) i`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
}

func TestMigration205_ChatMessageURIIndex(t *testing.T) {
	requireIndexMigration(t, "migrate205", 205, chatURIIndex,
		`.chat_message USING btree (uri) WHERE (uri IS NOT NULL)`)
}

// Every chat message received over federation is looked up by URI first, so
// the lookup must not read the whole table.
func TestFindMessageByURI_UsesIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "chaturiplan")
	require.NoError(t, runMigrate(m.Up))
	seedChatRooms(t, db)
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		msg, err := NewChatRepository(s).FindMessageByURI("https://remote.example/m/1500")
		require.NoError(t, err)
		require.Equal(t, "m01500", msg.ID)
	})
	requireIndexPlan(t, db, "chat_message", chatURIIndex, "uri", sql, vars)
}
