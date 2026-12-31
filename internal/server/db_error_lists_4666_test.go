package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// failingReads makes the reads of one table fail on a connection.
type failingReads struct {
	table atomic.Pointer[string]
	hits  atomic.Int32
}

func (f *failingReads) fail(table string) {
	f.hits.Store(0)
	f.table.Store(&table)
}

func (f *failingReads) stop() { f.table.Store(nil) }

func (f *failingReads) hook(tx *gorm.DB) {
	table := f.table.Load()
	if table == nil {
		return
	}
	// Raw の文は Table が空なので、組み立て済みの SQL から見る。
	if tx.Statement.Table == *table || strings.Contains(tx.Statement.SQL.String(), `"`+*table+`"`) {
		f.hits.Add(1)
		_ = tx.AddError(errors.New("dial tcp 127.0.0.1:5432: connect: connection refused"))
	}
}

// openFailingDB opens a connection of the test's own whose reads can be failed.
//
// 他のテストと共有する serverIntegrationDB に callback を足すと、動いている別の
// サーバーのクエリと競合するので、接続を分ける。
func openFailingDB(t *testing.T) (*gorm.DB, *failingReads) {
	t.Helper()
	if serverIntegrationDB == nil {
		t.Skip("PostgreSQL unavailable")
	}
	db := testutil.MustOpenTestDB()
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	f := &failingReads{}
	const name = "test:fail_4666"
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, f.hook))
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register(name, f.hook))
	return db, f
}

// A list or a count that could not be read must not look like an empty one
// (#4666): clients keep an empty 200 as the right answer. Every case is also
// sent without the failure, so that the endpoint is known to have something to
// return.
func TestListsAndCounts_DBFailureIs500(t *testing.T) {
	db, reads := openFailingDB(t)
	cleanupPluginAccountUsers(t, db, "dbe_a", "dbe_b", "dbe_c", "dbe_d")
	srv := newServerWithDB(t, db, func(*config.Config) {})
	const token = "dbetokenxxxx4666"
	createLocalUser(t, db, "dbea", "dbe_a", token, "p", true)
	createLocalUser(t, db, "dbeb", "dbe_b", "dbetokenxxxx466b", "p", false)
	// users/notes と users/pages は、直前に引いた利用者を短い間覚えている経路を通る。
	// 項目ごとに別の利用者にして、障害中の読み取りが必ず DB へ届くようにする。
	createLocalUser(t, db, "dbec", "dbe_c", "dbetokenxxxx466c", "p", false)
	createLocalUser(t, db, "dbed", "dbe_d", "dbetokenxxxx466d", "p", false)
	require.NoError(t, db.Exec(`UPDATE "user" SET "isExplorable" = true, "updatedAt" = now() WHERE "id" IN ('dbea','dbeb')`).Error)

	create := func(v any) {
		t.Helper()
		// ID は固定なので、途中で止まった前の実行の残りを先に消す。
		require.NoError(t, db.Delete(v).Error)
		require.NoError(t, db.Create(v).Error)
		t.Cleanup(func() { assert.NoError(t, db.Delete(v).Error) })
	}
	n := 0
	id := func() string { n++; return fmt.Sprintf("a0000000004666%02d", n) }
	now := time.Now()
	hello, me, other := "hello", "dbea", "dbeb"
	room := &model.ChatRoom{ID: id(), Name: "theirs", OwnerID: "dbeb"}
	create(room)
	create(&model.ChatRoom{ID: id(), Name: "mine", OwnerID: me})
	create(&model.ChatRoomMembership{ID: id(), UserID: me, RoomID: room.ID})
	create(&model.ChatMessage{ID: id(), FromUserID: "dbeb", ToUserID: &me, Text: &hello})
	create(&model.ChatMessage{ID: id(), FromUserID: "dbeb", ToRoomID: &room.ID, Text: &hello})
	create(&model.ReversiGame{ID: id(), User1ID: me, User2ID: "dbeb", IsStarted: true, StartedAt: &now, Map: model.StringArray{"--"}, BW: "random", Logs: []byte("[]")})
	create(&model.NoteDraft{ID: id(), UserID: me, Text: &hello, Visibility: "public"})
	note := &model.Note{ID: id(), UserID: "dbeb", Text: &hello, Visibility: "public", Tags: model.StringArray{"dbe4666"}}
	create(note)
	theirNote := &model.Note{ID: id(), UserID: "dbed", Text: &hello, Visibility: "public"}
	create(theirNote)
	create(&model.Page{ID: id(), UserID: "dbec", Title: "p", Name: "p", Visibility: "public", UpdatedAt: now, Content: []byte("[]"), Variables: []byte("[]"), Font: "serif"})
	create(&model.Blocking{ID: id(), BlockerID: me, BlockeeID: "dbeb"})
	create(&model.Muting{ID: id(), MuterID: me, MuteeID: "dbeb"})
	create(&model.RenoteMuting{ID: id(), MuterID: me, MuteeID: "dbeb"})
	create(&model.FollowRequest{ID: id(), FollowerID: "dbeb", FolloweeID: me})
	create(&model.FollowRequest{ID: id(), FollowerID: me, FolloweeID: "dbeb"})
	create(&model.Following{ID: id(), FollowerID: me, FolloweeID: "dbeb"})
	create(&model.SilentFollow{ID: id(), FollowerID: "dbeb", FolloweeID: me})
	create(&model.RegistrationTicket{ID: id(), Code: "DBE4666", CreatedByID: &me, UsedByID: &other, UsedAt: &now})
	create(&model.Emoji{ID: id(), Name: "dbe4666", OriginalURL: "https://remote.example/e", PublicURL: "https://remote.example/e"})
	create(&model.AvatarDecoration{ID: id(), Name: "dbe4666", URL: "https://remote.example/d"})
	create(&model.RetentionAggregation{ID: id(), CreatedAt: now, UpdatedAt: now, DateKey: "dbe-4666", UsersCount: 1, UserIDs: model.StringArray{}, Data: []byte("{}")})
	require.NoError(t, db.Create(&model.UserIP{CreatedAt: now, UserID: me, IP: "192.0.2.46", LastSeenAt: now, ObservationCount: 1}).Error)
	t.Cleanup(func() { db.Where(`"userId" = ?`, me).Delete(&model.UserIP{}) })
	list := &model.UserList{ID: id(), UserID: me, Name: "l", IsPublic: true}
	create(list)
	t.Cleanup(func() { db.Where(`"userId" = ?`, me).Delete(&model.UserList{}) })
	create(&model.UserListMembership{ID: id(), UserID: "dbeb", UserListID: list.ID, UserListUserID: &me})
	require.Equal(t, http.StatusNoContent, postJSON(t, srv, "/api/admin/update-meta", token, map[string]any{"pinnedUsers": []string{"@dbe_b"}}).Code)
	t.Cleanup(func() {
		assert.NoError(t, db.Exec(`UPDATE "meta" SET "pinnedUsers" = '{}'`).Error)
	})

	type body = map[string]any
	for _, tt := range []struct {
		path, table string
		body        body
		anonymous   bool
		want        string // 障害の無いときの応答に含まれるもの
	}{
		{path: "chat/rooms/owned", table: "chat_room", want: `"mine"`},
		{path: "chat/rooms/joined", table: "chat_room", want: `"theirs"`},
		{path: "chat/messages", table: "chat_message", body: body{"roomId": room.ID}, want: hello},
		{path: "chat/messages", table: "chat_message", body: body{"userId": "dbeb"}, want: hello},
		{path: "chat/messages/search", table: "chat_message", body: body{"query": hello}, want: hello},
		{path: "chat/unread-count", table: "chat_message", want: `"count":1`},
		{path: "reversi/games", table: "reversi_game", want: `"dbeb"`},
		{path: "reversi/games", table: "reversi_game", body: body{"my": true}, want: `"dbeb"`},
		{path: "following/list", table: "user", want: `"dbe_b"`},
		{path: "following/requests/list", table: "user", want: `"dbe_b"`},
		{path: "following/requests/sent", table: "user", want: `"dbe_b"`},
		{path: "following/silent/list", table: "user", want: `"dbe_b"`},
		{path: "blocking/list", table: "user", want: `"dbe_b"`},
		{path: "mute/list", table: "user", want: `"dbe_b"`},
		{path: "renote-mute/list", table: "user", want: `"dbe_b"`},
		{path: "notes/drafts/list", table: "note_draft", want: hello},
		{path: "notes/drafts/count", table: "note_draft", want: "1"},
		{path: "notes", table: "note", want: note.ID},
		{path: "notes", table: "note", body: body{"noteIds": []string{note.ID}}, want: note.ID},
		{path: "notes/show-partial-bulk", table: "note", body: body{"noteIds": []string{note.ID}}, want: note.ID},
		{path: "notes/search-by-tag", table: "note", body: body{"tag": "dbe4666"}, anonymous: true, want: note.ID},
		{path: "users", table: "user", anonymous: true, want: `"dbe_b"`},
		{path: "users/notes", table: "user", body: body{"userId": "dbed"}, anonymous: true, want: theirNote.ID},
		{path: "users/pages", table: "user", body: body{"userId": "dbec"}, anonymous: true, want: `"dbe_c"`},
		{path: "pinned-users", table: "user", anonymous: true, want: `"dbe_b"`},
		{path: "emojis", table: "emoji", anonymous: true, want: `"dbe4666"`},
		{path: "get-avatar-decorations", table: "avatar_decoration", anonymous: true, want: `"dbe4666"`},
		{path: "retention", table: "retention_aggregation", anonymous: true, want: `"users":1`},
		{path: "invite/list", table: "registration_ticket", want: "DBE4666"},
		{path: "invite/list", table: "user", want: `"dbe_b"`},
		{path: "admin/get-user-ips", table: "user_ip", body: body{"userId": me}, want: "192.0.2.46"},
		{path: "users/lists/list", table: "user_list_membership", want: `"userIds":["dbeb"]`},
		{path: "users/lists/show", table: "user_list_membership", body: body{"listId": list.ID}, want: `"userIds":["dbeb"]`},
		{path: "users/lists/show", table: "user_list_favorite", body: body{"listId": list.ID, "forPublic": true}, want: `"likedCount":0`},
		{path: "users/lists/update", table: "user_list_membership", body: body{"listId": list.ID, "name": "renamed"}, want: `"userIds":["dbeb"]`},
	} {
		t.Run(fmt.Sprintf("%s %s %v", tt.path, tt.table, tt.body), func(t *testing.T) {
			tok := token
			if tt.anonymous {
				tok = ""
			} else {
				// 認証の読み取りを先に済ませ、障害を一覧の読み取りだけに当てる。
				require.Equal(t, http.StatusOK, postJSON(t, srv, "/api/i", tok, body{}).Code)
			}
			if tt.body == nil {
				tt.body = body{}
			}
			reads.fail(tt.table)
			t.Cleanup(reads.stop)
			// 障害を先に流す。正常な応答を先に返すと、キャッシュに隠れる。
			failed := postJSON(t, srv, "/api/"+tt.path, tok, tt.body)
			reads.stop()
			require.Positive(t, reads.hits.Load(), "no read of %s failed", tt.table)
			assert.Equal(t, http.StatusInternalServerError, failed.Code, failed.Body.String())
			assert.Contains(t, failed.Body.String(), "INTERNAL_ERROR")

			ok := postJSON(t, srv, "/api/"+tt.path, tok, tt.body)
			assert.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
			assert.Contains(t, ok.Body.String(), tt.want)
		})
	}

	// 元のリストを読めないときは、空のリストを作らずに失敗する。
	t.Run("users/lists/create-from-public", func(t *testing.T) {
		copies := func() (n int64) {
			require.NoError(t, db.Model(&model.UserList{}).Where(`"userId" = ? AND "name" = 'copy'`, me).Count(&n).Error)
			return n
		}
		req := body{"listId": list.ID, "name": "copy"}
		for _, table := range []string{"user_list_membership", "blocking"} {
			before := copies()
			reads.fail(table)
			failed := postJSON(t, srv, "/api/users/lists/create-from-public", token, req)
			reads.stop()
			require.Positive(t, reads.hits.Load(), "no read of %s failed", table)
			assert.Equal(t, http.StatusInternalServerError, failed.Code, failed.Body.String())
			if table == "user_list_membership" {
				assert.Equal(t, before, copies(), "must not leave an empty list")
			}
		}
		ok := postJSON(t, srv, "/api/users/lists/create-from-public", token, req)
		assert.Equal(t, http.StatusOK, ok.Code)
		assert.Contains(t, ok.Body.String(), `"userIds":["dbeb"]`)
	})

	// 書き込みの後に失敗を返さない。
	t.Run("users/lists/update keeps the list on failure", func(t *testing.T) {
		reads.fail("user_list_membership")
		failed := postJSON(t, srv, "/api/users/lists/update", token, body{"listId": list.ID, "name": "after failure"})
		reads.stop()
		require.Equal(t, http.StatusInternalServerError, failed.Code)
		var got model.UserList
		require.NoError(t, db.First(&got, `"id" = ?`, list.ID).Error)
		assert.NotEqual(t, "after failure", got.Name)
	})

	// 列に入らないタグは、500 ではなく一致なし。
	t.Run("notes/search-by-tag of an unstorable tag", func(t *testing.T) {
		rec := postJSON(t, srv, "/api/notes/search-by-tag", "", body{"tag": "a\x00b"})
		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `[]`, rec.Body.String())
	})

	// 存在しない利用者は、今までどおり空の一覧。
	for _, path := range []string{"users/notes", "users/pages"} {
		t.Run(path+" of a missing user", func(t *testing.T) {
			rec := postJSON(t, srv, "/api/"+path, "", body{"userId": "a000000000466699"})
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.JSONEq(t, `[]`, rec.Body.String())
		})
	}
}
