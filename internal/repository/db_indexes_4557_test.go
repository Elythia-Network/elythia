package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	chatURIIndex     = "IDX_chat_message_uri"
	chatRoomIndex    = "IDX_chat_message_toRoomId_id"
	driveFolderIndex = "IDX_bb90d1956dafc4068c28aa7560"
	usernameIndex    = "IDX_user_usernameLower_prefix"
)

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

func TestMigration206_ChatMessageRoomIndex(t *testing.T) {
	requireIndexMigration(t, "migrate206", 206, chatRoomIndex,
		`.chat_message USING btree ("toRoomId", id) WHERE ("toRoomId" IS NOT NULL)`)
}

// The room history starts from the viewer's own rooms and takes the latest
// message of each, so it must not depend on how many messages other rooms have.
func TestListRoomHistory_ReadsOnlyOwnRooms(t *testing.T) {
	db, m := openPerfIndexSchema(t, "roomhistoryplan")
	require.NoError(t, runMigrate(m.Up))
	seedChatRooms(t, db)
	// u1はr1の持ち主で、r3のメンバー。r1にはメンバーの行もあり、2回数えない。
	require.NoError(t, db.Exec(`INSERT INTO "chat_room_membership" ("id", "userId", "roomId")
		VALUES ('a', 'u1', 'r3'), ('b', 'u1', 'r1'), ('c', 'u2', 'r4')`).Error)

	latest := func(room string) string {
		var id string
		require.NoError(t, db.Raw(`SELECT max(id) FROM "chat_message" WHERE "toRoomId" = ?`, room).Scan(&id).Error)
		return id
	}
	rooms, err := NewChatRepository(db).ListRoomHistory("u1", 2, "")
	require.NoError(t, err)
	var ids []string
	for _, msg := range rooms {
		ids = append(ids, msg.ID)
	}
	assert.ElementsMatch(t, []string{latest("r1"), latest("r3")}, ids)

	// 最後に流れるのは本文の取得なので、一覧のSQLだけを拾うために、会話の無い
	// 利用者で呼ぶ。
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		got, err := NewChatRepository(s).ListRoomHistory("nobody", 10, "")
		require.NoError(t, err)
		require.Empty(t, got)
	})
	require.Contains(t, sql, "chat_room_membership")
	requireIndexPlan(t, db, "chat_message", chatRoomIndex, `toRoomId`, sql, vars)
}

// The per-conversation unread checks and the bulk read of a DM must read only
// the unread rows through the partial index of 000156.
func TestDMRead_UsesUnreadIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "dmreadplan")
	require.NoError(t, runMigrate(m.Up))
	seedChatRooms(t, db)
	// 普段の状態に合わせ、u2からu1への1通を残してすべて既読にする。
	require.NoError(t, db.Exec(`UPDATE "chat_message" SET "reads" = ARRAY["toUserId"]
		WHERE "toUserId" IS NOT NULL AND id <> 'm00001'`).Error)
	// VACUUM では、ほかの接続が古いスナップショットを持つ間は索引の統計が更新されず、
	// 部分索引が選ばれない。ANALYZE は、その間でも更新する。
	require.NoError(t, db.Exec(`ANALYZE "chat_message"`).Error)
	require.EqualValues(t, "u2", func() (from string) {
		require.NoError(t, db.Raw(`SELECT "fromUserId" FROM "chat_message" WHERE id = 'm00001' AND "toUserId" = 'u1'`).Scan(&from).Error)
		return from
	}())

	for _, tc := range []struct {
		name string
		run  func(ChatRepository)
	}{
		{"HasUnreadFromUser", func(r ChatRepository) {
			unread, err := r.HasUnreadFromUser("u1", "u2")
			require.NoError(t, err)
			assert.True(t, unread)
		}},
		{"UnreadFromUsers", func(r ChatRepository) {
			unread, err := r.UnreadFromUsers("u1", []string{"u2", "u3"})
			require.NoError(t, err)
			assert.Equal(t, map[string]bool{"u2": true}, unread)
		}},
		{"MarkAllReadFromUser", func(r ChatRepository) {
			require.NoError(t, r.MarkAllReadFromUser("u1", "u2"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql, vars := recordSQL(t, db, func(s *gorm.DB) { tc.run(NewChatRepository(s)) })
			requireIndexPlan(t, db, "chat_message", chatUnreadIndex, "toUserId", sql, vars)
		})
	}
	unread, err := NewChatRepository(db).HasUnreadFromUser("u1", "u2")
	require.NoError(t, err)
	assert.False(t, unread, "既読にした後も未読のまま")
}

// Marking a room read and asking whether it is unread look only at the newest
// messages, not at everything the reader has already read.
func TestRoomRead_StopsAtNewestReadMessage(t *testing.T) {
	db, m := openPerfIndexSchema(t, "roomreadplan")
	require.NoError(t, runMigrate(m.Up))
	seedChatRooms(t, db)
	repo := NewChatRepository(db)
	unreadCount := func() (n int64) {
		require.NoError(t, db.Raw(`SELECT count(*) FROM "chat_message"
			WHERE "toRoomId" = 'r1' AND "fromUserId" <> 'u1' AND NOT ("reads" @> ARRAY['u1']::varchar[])`).Scan(&n).Error)
		return n
	}
	requireUnread := func(want bool) {
		t.Helper()
		one, err := repo.HasUnreadInRoom("u1", "r1")
		require.NoError(t, err)
		assert.Equal(t, want, one)
		many, err := repo.UnreadInRooms("u1", []string{"r1", "none"})
		require.NoError(t, err)
		assert.Equal(t, want, many["r1"])
		assert.NotContains(t, many, "none")
	}

	// 一度も読んでいなければ、最初の1回で全部に付く。
	require.EqualValues(t, 400, unreadCount())
	requireUnread(true)
	require.NoError(t, repo.MarkAllReadInRoom("u1", "r1"))
	assert.Zero(t, unreadCount())
	requireUnread(false)

	// 他人のメッセージの後に自分のメッセージが続いても、未読は残る。
	require.NoError(t, db.Exec(`INSERT INTO "chat_message" ("id", "fromUserId", "toRoomId")
		VALUES ('n1', 'u2', 'r1'), ('n2', 'u3', 'r1'), ('n3', 'u1', 'r1')`).Error)
	requireUnread(true)
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		require.NoError(t, NewChatRepository(s).MarkAllReadInRoom("u1", "r1"))
	})
	assert.Zero(t, unreadCount())
	requireUnread(false)
	var own []string
	require.NoError(t, db.Raw(`SELECT id FROM "chat_message" WHERE "fromUserId" = 'u1' AND "reads" @> ARRAY['u1']::varchar[]`).Scan(&own).Error)
	assert.Empty(t, own, "自分のメッセージに既読を付けた")

	// 書き換える範囲の始まりも、既読の最新を探すのも、同じ索引で行う。
	requireIndexPlan(t, db, "chat_message", chatRoomIndex, `toRoomId.*id\)?::text > `, sql, vars)
	sql, vars = recordSQL(t, db, func(s *gorm.DB) {
		_, err := NewChatRepository(s).UnreadInRooms("u1", []string{"r1", "r2"})
		require.NoError(t, err)
	})
	requireIndexPlan(t, db, "chat_message", chatRoomIndex, "toRoomId", sql, vars)
}

func TestMigration207_DriveFileFolderIndex(t *testing.T) {
	requireIndexMigration(t, "migrate207", 207, driveFolderIndex,
		`.drive_file USING btree ("folderId") WHERE ("folderId" IS NOT NULL)`)
}

// On a DB carried over from TS, upstream's index on the same column has the
// same name, so 000207 must leave it as it is.
func TestMigration207_TSBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate207ts")
	require.NoError(t, runMigrate(func() error { return m.Migrate(206) }))
	require.NoError(t, db.Exec(`CREATE INDEX "`+driveFolderIndex+`" ON "drive_file" ("folderId")`).Error)
	require.NoError(t, runMigrate(func() error { return m.Migrate(207) }))
	assert.EqualValues(t, 1, indexesLeadingWith(t, db, "drive_file", "folderId"))
}

// Counting a folder's files, and the foreign key that clears folderId when a
// folder is deleted, look files up by folderId alone.
func TestDriveFileByFolder_UsesIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "drivefolderplan")
	require.NoError(t, runMigrate(m.Up))
	for _, stmt := range []string{
		`INSERT INTO "user" ("id", "username", "usernameLower")
			SELECT 'u' || i, 'u' || i, 'u' || i FROM generate_series(1, 1000) i`,
		`INSERT INTO "drive_folder" ("id", "name", "userId") SELECT 'f' || i, 'f', 'u1' FROM generate_series(1, 20) i`,
		`INSERT INTO "drive_file" ("id", "userId", "folderId", "md5", "name", "type", "size", "url", "storedInternal")
			SELECT 'd' || i, 'u' || (i % 1000 + 1), CASE WHEN i % 1000 = 0 THEN 'f' || (i / 1000) END,
				'', 'n', 'image/png', 1, 'https://local.example/' || i, true
			FROM generate_series(1, 20000) i`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}

	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		n, err := NewDriveFileRepository(s).CountByFolder("f3")
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
	})
	requireIndexPlan(t, db, "drive_file", driveFolderIndex, "folderId", sql, vars)
	requireIndexPlan(t, db, "drive_file", driveFolderIndex, "folderId",
		`UPDATE ONLY "drive_file" SET "folderId" = NULL WHERE $1 OPERATOR(pg_catalog.=) "folderId"::text`, []any{"f3"})
}

func TestMigration208_UsernamePrefixIndex(t *testing.T) {
	requireIndexMigration(t, "migrate208", 208, usernameIndex,
		`."user" USING btree ("usernameLower" text_pattern_ops)`)
}

// The user picker searches by username prefix on every keystroke, so it must
// read an index range whatever the collation of the database is.
func TestSearchByUsernameAndHost_UsesPrefixIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "userprefixplan")
	require.NoError(t, runMigrate(m.Up))
	require.NoError(t, db.Exec(`INSERT INTO "user" ("id", "username", "usernameLower", "host")
		SELECT 'u' || i, 'name' || i, 'name' || i, CASE WHEN i % 10 > 0 THEN 'h' || (i % 100) END
		FROM generate_series(1, 20000) i`).Error)
	require.NoError(t, db.Exec(`INSERT INTO "user" ("id", "username", "usernameLower")
		VALUES ('x1', 'a_b', 'a_b'), ('x2', 'a_bc', 'a_bc'), ('x3', 'a1b', 'a1b'), ('x4', 'a_c', 'a_c'), ('x5', 'a_', 'a_')`).Error)

	var ids []string
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		users, err := NewUserRepository(s).SearchByUsernameAndHost("a_b", nil, false, "", 10)
		require.NoError(t, err)
		for _, u := range users {
			ids = append(ids, u.ID)
		}
	})
	assert.ElementsMatch(t, []string{"x1", "x2"}, ids)
	requireIndexPlan(t, db, "user", usernameIndex, "usernameLower.*~>=~.*usernameLower.*~<~", sql, vars)

	// ログイン中は、フォロー中の人とそれ以外の人を続けて読む (#4612)。どちらも利用者の表を
	// 頭から読まない。
	require.NoError(t, db.Exec(`INSERT INTO "following" ("id", "followerId", "followeeId")
		SELECT 'f' || i, 'u1', 'u' || i FROM generate_series(2, 1000) i`).Error)
	rec := &sqlRecorder{Interface: logger.Discard}
	_, err := NewUserRepository(db.Session(&gorm.Session{Logger: rec})).SearchByUsernameAndHost("a_b", nil, false, "u1", 10)
	require.NoError(t, err)
	require.Len(t, rec.all, 2)
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			require.NoError(t, db.Exec(`ANALYZE "user", "following"`).Error)
		}
		for _, s := range rec.all {
			plan := genericPlan(t, db, s.sql, s.vars)
			assert.NotRegexp(t, `Seq Scan on "?(user|following)\b`, plan, "analyzed=%v:\n%s", analyzed, plan)
		}
	}
}
