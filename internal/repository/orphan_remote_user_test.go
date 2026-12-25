package repository

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

// seedRelayUser creates a remote user optionally marked as relay-observed.
func seedRelayUser(t *testing.T, id string, viaRelay bool, lastFetched *time.Time) *model.User {
	t.Helper()
	host := "orphan.example"
	u := &model.User{
		ID: id, Username: id, UsernameLower: id, Host: &host,
		LastFetchedAt: lastFetched, AvatarDecorations: datatypes.JSON([]byte("[]")),
	}
	require.NoError(t, testDB.Create(u).Error)
	t.Cleanup(func() { cleanupUser(t, id) })
	if viaRelay {
		require.NoError(t, NewRelayObservedUserRepository(testDB).MarkObserved(id))
	}
	return u
}

func longAgo() *time.Time  { t := time.Now().Add(-90 * 24 * time.Hour); return &t }
func recently() *time.Time { t := time.Now().Add(-1 * time.Hour); return &t }

// TestDeleteOrphanRemoteUsers_OnlyRelayDerived は本機能の核心。
// リレー由来でない孤児は、条件を満たしていても消さない。
func TestDeleteOrphanRemoteUsers_OnlyRelayDerived(t *testing.T) {
	r := NewUserRepository(testDB)
	seedRelayUser(t, "orph_relay", true, longAgo())
	seedRelayUser(t, "orph_direct", false, longAgo())

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)

	_, err = r.FindByID("orph_relay")
	assert.Error(t, err, "リレー由来の孤児は消える")
	_, err = r.FindByID("orph_direct")
	assert.NoError(t, err, "リレー由来でない孤児は残る (意図して観測したもの)")
}

// 猶予期間内は消さない。ResolveActor は actorTTL で lastFetchedAt を更新する
// ため、短い猶予だと活動中の著者が削除・再フェッチを繰り返す。
func TestDeleteOrphanRemoteUsers_RespectsGrace(t *testing.T) {
	r := NewUserRepository(testDB)
	seedRelayUser(t, "orph_recent", true, recently())

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)

	_, err = r.FindByID("orph_recent")
	assert.NoError(t, err, "猶予期間内は残る")
}

// **必須ガード**: ノートが残っているユーザーは消さない。
// note.userId が CASCADE なので、消すとそのノートも道連れになる。
func TestDeleteOrphanRemoteUsers_KeepsUsersWithNotes(t *testing.T) {
	r := NewUserRepository(testDB)
	nr := NewNoteRepository(testDB)
	u := seedRelayUser(t, "orph_hasnote", true, longAgo())
	host := "orphan.example"
	n := &model.Note{
		ID: "orph_note_1", UserID: u.ID, UserHost: &host,
		Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}")),
	}
	require.NoError(t, nr.Create(n))
	defer cleanupNote(t, n.ID)

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)

	_, err = r.FindByID(u.ID)
	assert.NoError(t, err, "ノートが残っているユーザーは消さない")
	_, err = nr.FindByID(n.ID)
	assert.NoError(t, err, "ノートも道連れにならない")
}

// 関係を持つユーザーは残る。
func TestDeleteOrphanRemoteUsers_KeepsReferencedUsers(t *testing.T) {
	r := NewUserRepository(testDB)
	local := insertTestUser(t, "orph_lu", "orphlu")
	defer cleanupUser(t, local.ID)

	for _, tc := range []struct {
		name   string
		id     string
		attach func(t *testing.T, uid string)
	}{
		{"フォローされている", "orph_followed", func(t *testing.T, uid string) {
			f := &model.Following{ID: "orphf_" + uid, FollowerID: local.ID, FolloweeID: uid}
			require.NoError(t, testDB.Create(f).Error)
			t.Cleanup(func() { testDB.Delete(&model.Following{}, "id = ?", f.ID) })
		}},
		{"ブロックされている", "orph_blocked", func(t *testing.T, uid string) {
			b := &model.Blocking{ID: "orphb_" + uid, BlockerID: local.ID, BlockeeID: uid}
			require.NoError(t, testDB.Create(b).Error)
			t.Cleanup(func() { testDB.Delete(&model.Blocking{}, "id = ?", b.ID) })
		}},
		{"ミュートされている", "orph_muted", func(t *testing.T, uid string) {
			m := &model.Muting{ID: "orphm_" + uid, MuterID: local.ID, MuteeID: uid}
			require.NoError(t, testDB.Create(m).Error)
			t.Cleanup(func() { testDB.Delete(&model.Muting{}, "id = ?", m.ID) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedRelayUser(t, tc.id, true, longAgo())
			tc.attach(t, tc.id)

			_, err := r.DeleteOrphanRemoteUsers(30, 100)
			require.NoError(t, err)

			_, err = r.FindByID(tc.id)
			assert.NoError(t, err, "関係を持つユーザーは残る")
		})
	}
}

// system_account (リレー actor / instance actor / proxy) は消さない。
func TestDeleteOrphanRemoteUsers_KeepsSystemAccounts(t *testing.T) {
	r := NewUserRepository(testDB)
	seedRelayUser(t, "orph_system", true, longAgo())
	sa := &model.SystemAccount{ID: "orph_sa", UserID: "orph_system", Type: "orphan-test"}
	require.NoError(t, testDB.Create(sa).Error)
	defer testDB.Delete(&model.SystemAccount{}, "id = ?", sa.ID)

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)

	_, err = r.FindByID("orph_system")
	assert.NoError(t, err, "system_account は消さない")
}

// ローカルユーザーは対象外。
func TestDeleteOrphanRemoteUsers_SkipsLocalUsers(t *testing.T) {
	r := NewUserRepository(testDB)
	local := insertTestUser(t, "orph_loc2", "orphloc2")
	defer cleanupUser(t, local.ID)
	require.NoError(t, NewRelayObservedUserRepository(testDB).MarkObserved(local.ID))

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)

	_, err = r.FindByID(local.ID)
	assert.NoError(t, err, "ローカルユーザーは消さない")
}

// 削除で relay_observed_user 側も CASCADE で落ちること。
func TestDeleteOrphanRemoteUsers_CascadesMarker(t *testing.T) {
	r := NewUserRepository(testDB)
	seedRelayUser(t, "orph_cascade", true, longAgo())

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)

	var n int64
	require.NoError(t, testDB.Model(&model.RelayObservedUser{}).
		Where(`"userId" = ?`, "orph_cascade").Count(&n).Error)
	assert.Zero(t, n, "印も CASCADE で落ちること")
}

// MarkObserved は重複しても落ちない (並行 inbox job で起こりうる)。
func TestMarkObserved_Idempotent(t *testing.T) {
	seedRelayUser(t, "orph_dup", false, longAgo())
	repo := NewRelayObservedUserRepository(testDB)
	require.NoError(t, repo.MarkObserved("orph_dup"))
	require.NoError(t, repo.MarkObserved("orph_dup"))
	assert.NoError(t, repo.MarkObserved(""))
}

// CASCADE で道連れになる、こちらの利用者とモデレーターの記録を持つ利用者は残る。
// 参照する列ごとに 1 行だけ置く。
func TestDeleteOrphanRemoteUsers_KeepsRecordsAboutTheUser(t *testing.T) {
	r := NewUserRepository(testDB)
	local := insertTestUser(t, "orph_rl", "orphrl")
	t.Cleanup(func() { cleanupUser(t, local.ID) })
	seedQuoteAuthNote(t, "orph_rn", local.ID)
	for table, sql := range map[string]string{
		"user_list": `INSERT INTO "user_list" (id, "userId", name) VALUES ('orph_x', @local, 'l')`,
		"role":      `INSERT INTO "role" (id, name) VALUES ('orph_x', 'r')`,
		"chat_room": `INSERT INTO "chat_room" (id, name, "ownerId") VALUES ('orph_x', 'r', @local)`,
	} {
		require.NoError(t, testDB.Exec(strings.ReplaceAll(sql, "@local", "'"+local.ID+"'")).Error, table)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "` + table + `" WHERE id = 'orph_x'`) })
	}

	for i, tc := range []struct{ name, sql string }{
		{"suspended", `UPDATE "user" SET "isSuspended" = true WHERE id = @uid`},
		{"deleted", `UPDATE "user" SET "isDeleted" = true WHERE id = @uid`},
		{"unsuspended by a moderator", `INSERT INTO "user_suspension_origin" ("userId", origin) VALUES (@uid, 'local')`},
		{"reported", `INSERT INTO "abuse_user_report" (id, "targetUserId", "reporterId") VALUES (@uid, @uid, @local)`},
		{"reporter", `INSERT INTO "abuse_user_report" (id, "targetUserId", "reporterId") VALUES (@uid, @local, @uid)`},
		{"role", `INSERT INTO "role_assignment" (id, "userId", "roleId") VALUES (@uid, @uid, 'orph_x')`},
		{"moderation note", `INSERT INTO "user_profile" ("userId", "moderationNote") VALUES (@uid, 'watch')`},
		{"list", `INSERT INTO "user_list_membership" (id, "userListId", "userId") VALUES (@uid, 'orph_x', @uid)`},
		{"memo", `INSERT INTO "user_memo" (id, "userId", "targetUserId", memo) VALUES (@uid, @local, @uid, 'm')`},
		{"renote mute", `INSERT INTO "renote_muting" (id, "muterId", "muteeId") VALUES (@uid, @local, @uid)`},
		{"silent follower", `INSERT INTO "silent_follow" (id, "followerId", "followeeId") VALUES (@uid, @uid, @local)`},
		{"silent followee", `INSERT INTO "silent_follow" (id, "followerId", "followeeId") VALUES (@uid, @local, @uid)`},
		{"quote approval", `INSERT INTO "note_quote_authorization" (id, "noteId", "quoterId", "quotingUri") VALUES (@uid, 'orph_rn', @uid, 'https://orphan.example/q')`},
		{"poll vote", `INSERT INTO "poll_vote" (id, "userId", "noteId", choice) VALUES (@uid, @uid, 'orph_rn', 0)`},
		{"reversi user1", `INSERT INTO "reversi_game" (id, "user1Id", "user2Id") VALUES (@uid, @uid, @local)`},
		{"reversi user2", `INSERT INTO "reversi_game" (id, "user1Id", "user2Id") VALUES (@uid, @local, @uid)`},
		{"chat sender", `INSERT INTO "chat_message" (id, "fromUserId", "toUserId") VALUES (@uid, @uid, @local)`},
		{"chat recipient", `INSERT INTO "chat_message" (id, "fromUserId", "toUserId") VALUES (@uid, @local, @uid)`},
		{"chat approval by", `INSERT INTO "chat_approval" (id, "userId", "otherId") VALUES (@uid, @uid, @local)`},
		{"chat approval of", `INSERT INTO "chat_approval" (id, "userId", "otherId") VALUES (@uid, @local, @uid)`},
		{"chat room owner", `INSERT INTO "chat_room" (id, name, "ownerId") VALUES (@uid, 'r', @uid)`},
		{"chat room member", `INSERT INTO "chat_room_membership" (id, "userId", "roomId") VALUES (@uid, @uid, 'orph_x')`},
		{"chat room invitee", `INSERT INTO "chat_room_invitation" (id, "userId", "roomId") VALUES (@uid, @uid, 'orph_x')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := fmt.Sprintf("orph_r%02d", i)
			seedRelayUser(t, uid, true, longAgo())
			sql := strings.NewReplacer("@uid", "'"+uid+"'", "@local", "'"+local.ID+"'").Replace(tc.sql)
			require.NoError(t, testDB.Exec(sql).Error)

			_, err := r.DeleteOrphanRemoteUsers(30, 100)
			require.NoError(t, err)
			_, err = r.FindByID(uid)
			assert.NoError(t, err)
		})
	}
}

// 何も書かれていない user_profile と、相手のサーバーに従って解除された凍結の由来は、
// 残す理由にならない (どちらも引き直せば元に戻る)。
func TestDeleteOrphanRemoteUsers_DropsRowsWithNothingOfOurs(t *testing.T) {
	r := NewUserRepository(testDB)
	seedRelayUser(t, "orph_plain", true, longAgo())
	require.NoError(t, r.CreateProfile(&model.UserProfile{UserID: "orph_plain"}))
	require.NoError(t, testDB.Exec(`INSERT INTO "user_suspension_origin" ("userId", origin) VALUES ('orph_plain', 'remote')`).Error)

	_, err := r.DeleteOrphanRemoteUsers(30, 100)
	require.NoError(t, err)
	_, err = r.FindByID("orph_plain")
	assert.ErrorIs(t, err, ErrNotFound)
}
