package repository

import (
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	followerHostIndex = "IDX_4ccd2239268ebbd1b35e318754"
	followeeHostIndex = "IDX_fcdafee716dfe9c3b5fde90f30"
	noteLocalIndex    = "IDX_note_local_id"
	chatUnreadIndex   = "IDX_chat_message_toUserId_unread"
)

// TestMigration153to156_Indexes checks that 000153-000156 create valid
// indexes with the intended definitions and that down removes them (#4329).
func TestMigration153to156_Indexes(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4329")
	want := map[string]string{
		followerHostIndex: `.following USING btree ("followerHost")`,
		followeeHostIndex: `.following USING btree ("followeeHost")`,
		noteLocalIndex:    `.note USING btree (id DESC) WHERE ("userHost" IS NULL)`,
		chatUnreadIndex:   `.chat_message USING btree ("toUserId") WHERE (("toUserId" IS NOT NULL) AND (NOT (reads @> ARRAY[("toUserId")::character varying])))`,
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	state := perfIndexState(t, db)
	for name, def := range want {
		valid, ok := state[name]
		require.True(t, ok, "%s が無い", name)
		assert.True(t, valid, "%s が INVALID のまま", name)
		var got string
		require.NoError(t, db.Raw(`
			SELECT pg_get_indexdef(c.oid) FROM pg_class c
			WHERE c.relnamespace = to_regnamespace(current_schema()) AND c.relname = ?`, name).Scan(&got).Error)
		assert.Contains(t, got, def, name)
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(152) }))
	state = perfIndexState(t, db)
	for name := range want {
		assert.NotContains(t, state, name, "down が %s を落としていない", name)
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	state = perfIndexState(t, db)
	for name := range want {
		assert.True(t, state[name], "up → down → up で %s が戻らない", name)
	}
}

// keepOnlyIndex drops every index on table except keep, so that the plan can
// read table only through keep (or a Seq Scan).
func keepOnlyIndex(t *testing.T, db *gorm.DB, table, keep string) {
	t.Helper()
	// 主キーは他の表のFKが参照しているので、FKごと外す(専用のschemaなので構わない)。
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
		  AND tc.relname = ? AND ic.relname <> ?`, table, keep).Scan(&others).Error)
	require.NotEmpty(t, others, "外す index を拾えていない")
	for _, o := range others {
		stmt := `DROP INDEX "` + o.Index + `"`
		if o.Constraint != nil {
			stmt = `ALTER TABLE "` + table + `" DROP CONSTRAINT "` + *o.Constraint + `" CASCADE`
		}
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
}

// genericPlan returns the EXPLAIN of sql under a generic plan with sequential
// scans discouraged, as a prepared statement reused by pgx would run.
func genericPlan(t *testing.T, db *gorm.DB, sql string, vars []interface{}) string {
	t.Helper()
	placeholders := make([]string, len(vars))
	for i := range vars {
		placeholders[i] = "?"
	}
	var lines []string
	require.NoError(t, db.Connection(func(conn *gorm.DB) error {
		defer conn.Exec(`DEALLOCATE gp_4329`) // PREPARE前に落ちたときのエラーは無視する
		tx := conn.Begin()
		require.NoError(t, tx.Error)
		defer tx.Rollback()
		for _, s := range []string{
			`SET LOCAL plan_cache_mode = force_generic_plan`,
			`SET LOCAL enable_seqscan = off`,
			`PREPARE gp_4329 AS ` + sql,
		} {
			require.NoError(t, tx.Exec(s).Error, s)
		}
		return tx.Raw(`EXPLAIN EXECUTE gp_4329(`+strings.Join(placeholders, ", ")+`)`, vars...).Scan(&lines).Error
	}))
	return strings.Join(lines, "\n")
}

// recordSQL runs fn against a repository built on a recording session and
// returns the SQL it ran.
func recordSQL(t *testing.T, db *gorm.DB, fn func(*gorm.DB)) (string, []interface{}) {
	t.Helper()
	rec := &sqlRecorder{Interface: logger.Discard}
	fn(db.Session(&gorm.Session{Logger: rec}))
	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.NotEmpty(t, rec.sql, "SQL を拾えていない")
	return rec.sql, rec.vars
}

// TestChatUnread_UsesUnreadIndex checks that the unread DM checks of /api/i
// and CountUnread read chat_message through the partial index of 000156,
// also under a generic plan (#4329).
func TestChatUnread_UsesUnreadIndex(t *testing.T) {
	// 述語を000156と同じ式で書かないと、plannerは部分indexを使えず、受け取った
	// DMを全部読む形に戻る。
	db, m := openPerfIndexSchema(t, "chatunread4329")
	// /api/iの未読は1文で複数の表を引くので、後のmigrationの表も要る。
	require.NoError(t, runMigrate(m.Up))
	keepOnlyIndex(t, db, "chat_message", chatUnreadIndex)

	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		_, err := NewMeUnreadFlagsRepository(s).ReadMeUnreadFlags("u1")
		require.NoError(t, err)
	})
	require.Contains(t, sql, `"chat_message"`, "/api/iの未読のSQLを拾えていない")
	plan := genericPlan(t, db, sql, vars)
	assert.Contains(t, plan, chatUnreadIndex, "/api/iの未読の判定で部分indexが使われない:\n%s", plan)
	assert.NotContains(t, plan, `Seq Scan on chat_message`, "/api/iの未読の判定がchat_messageを全部読む:\n%s", plan)

	sql, vars = recordSQL(t, db, func(s *gorm.DB) {
		n, err := NewChatRepository(s).CountUnread("u1")
		require.NoError(t, err)
		assert.Zero(t, n)
	})
	plan = genericPlan(t, db, sql, vars)
	assert.Contains(t, plan, chatUnreadIndex, "CountUnreadで部分indexが使われない:\n%s", plan)
	assert.NotContains(t, plan, `Seq Scan on chat_message`, "CountUnreadがchat_messageを全部読む:\n%s", plan)

	sql, vars = recordSQL(t, db, func(s *gorm.DB) {
		require.NoError(t, NewChatRepository(s).MarkAllRead("u1"))
	})
	require.Contains(t, sql, `UPDATE "chat_message"`, "MarkAllReadのSQLを拾えていない")
	plan = genericPlan(t, db, sql, vars)
	assert.Contains(t, plan, chatUnreadIndex, "MarkAllReadで部分indexが使われない:\n%s", plan)
	assert.NotContains(t, plan, `Seq Scan on chat_message`, "MarkAllReadがchat_messageを全部読む:\n%s", plan)
}

// TestLocalTimeline_UsesLocalNoteIndex checks that the DB path of the local
// timeline reads note through the partial index of 000155 (#4329).
func TestLocalTimeline_UsesLocalNoteIndex(t *testing.T) {
	db, m := openPerfIndexSchema(t, "localtl4329")
	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	keepOnlyIndex(t, db, "note", noteLocalIndex)

	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		_, err := NewNoteRepository(s).ListLocalTimeline(10, "", "", model.TimelineDBFilter{})
		require.NoError(t, err)
	})
	require.Contains(t, sql, `"userHost" IS NULL`, "ローカルのタイムラインのSQLを拾えていない")
	plan := genericPlan(t, db, sql, vars)
	assert.Contains(t, plan, noteLocalIndex, "ローカルのタイムラインで部分indexが使われない:\n%s", plan)
	assert.NotContains(t, plan, `Seq Scan on note`, "ローカルのタイムラインがnoteを全部読む:\n%s", plan)
}

// TestFollowingByHost_UsesHostIndexes checks that the per-host follow lists
// read following through the host indexes of 000153 and 000154 (#4329): the
// cursor forms behind federation/followers and federation/following, for an
// anonymous viewer and a signed-in one, and the offset form the admin uses.
func TestFollowingByHost_UsesHostIndexes(t *testing.T) {
	signedIn := model.FollowListViewer{UserID: "viewer"}
	for _, tc := range []struct {
		name  string
		index string
		run   func(FollowingRepository) error
	}{
		{"followers-cursor-anon", followeeHostIndex, func(r FollowingRepository) error {
			_, err := r.ListFollowersByHostCursor("remote.example", "", "", 10, model.FollowListViewer{})
			return err
		}},
		{"followers-cursor-viewer", followeeHostIndex, func(r FollowingRepository) error {
			_, err := r.ListFollowersByHostCursor("remote.example", "", "aaaaaaaaaaaaaaaa", 10, signedIn)
			return err
		}},
		{"following-cursor-anon", followerHostIndex, func(r FollowingRepository) error {
			_, err := r.ListFollowingByHostCursor("remote.example", "", "", 10, model.FollowListViewer{})
			return err
		}},
		{"following-cursor-viewer", followerHostIndex, func(r FollowingRepository) error {
			_, err := r.ListFollowingByHostCursor("remote.example", "", "aaaaaaaaaaaaaaaa", 10, signedIn)
			return err
		}},
		{"following-all", followerHostIndex, func(r FollowingRepository) error {
			_, err := r.ListFollowingByHost("remote.example", "aaaaaaaaaaaaaaaa", 10)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m := openPerfIndexSchema(t, "fh4329"+strings.ReplaceAll(tc.name, "-", ""))
			require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
			keepOnlyIndex(t, db, "following", tc.index)

			sql, vars := recordSQL(t, db, func(s *gorm.DB) {
				require.NoError(t, tc.run(NewFollowingRepository(s)))
			})
			plan := genericPlan(t, db, sql, vars)
			assert.Contains(t, plan, tc.index, "ホスト別のフォローの一覧でindexが使われない:\n%s", plan)
			// 閲覧者の「フォローしている人」を引く副問い合わせ(別名付きのfollowing)は、
			// ここでfollowingのほかのindexを外したせいで全部読むので、別名の無い主の
			// 走査だけを見る。
			assert.NotRegexp(t, `Seq Scan on following\s+\(`, plan, "ホスト別のフォローの一覧がfollowingを全部読む:\n%s", plan)
		})
	}
}

// TestMigration153to154_TSBorn checks that on a DB from TS, which already has
// upstream's host indexes under the same names, 000153 and 000154 add nothing
// (#4329).
func TestMigration153to154_TSBorn(t *testing.T) {
	db, m := openPerfIndexSchema(t, "migrate4329ts")
	require.NoError(t, runMigrate(func() error { return m.Migrate(152) }))
	for _, stmt := range []string{
		`CREATE INDEX "` + followerHostIndex + `" ON "following" ("followerHost")`,
		`CREATE INDEX "` + followeeHostIndex + `" ON "following" ("followeeHost")`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}

	require.NoError(t, runMigrate(func() error { return m.Migrate(156) }))
	assert.EqualValues(t, 1, indexesLeadingWith(t, db, "following", "followerHost"))
	assert.EqualValues(t, 1, indexesLeadingWith(t, db, "following", "followeeHost"))
	state := perfIndexState(t, db)
	assert.True(t, state[followerHostIndex])
	assert.True(t, state[followeeHostIndex])
}
