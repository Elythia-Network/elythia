package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// A row that was read must not be returned without the contents that could not
// be read (#4676): clients take the missing part as absent, and the post form
// even saves it back. Every case is also sent without the failure, so that the
// contents are known to be there.
func TestPartialContents_DBFailureIs500(t *testing.T) {
	db, reads := openFailingDB(t)
	// 1件だけ引いた利用者の行は短い間キャッシュされるので、持ち主は項目ごとに分ける。
	users := []string{"pca", "pcb", "pcc", "pcd", "pce", "pcf", "pcg", "pch"}
	names := make([]string, 0, len(users))
	for _, u := range users {
		names = append(names, "u_"+u)
	}
	cleanupPluginAccountUsers(t, db, names...)
	srv := newServerWithDB(t, db, func(*config.Config) {})
	token := func(u string) string { return "pctokenxx4676" + u }
	for _, u := range users {
		createLocalUser(t, db, u, "u_"+u, token(u), "p", false)
	}
	create := func(v any) {
		t.Helper()
		// ID は固定なので、途中で止まった前の実行の残りを先に消す。
		require.NoError(t, db.Delete(v).Error)
		require.NoError(t, db.Create(v).Error)
		t.Cleanup(func() { assert.NoError(t, db.Delete(v).Error) })
	}
	n := 0
	newID := func() string { n++; return fmt.Sprintf("a0000000004676%02d", n) }
	now := time.Now()
	me, other, hello, noteText, myText := "pca", "pcb", "hello", "NOTE4676", "MINE4676"

	file := &model.DriveFile{ID: newID(), UserID: &me, MD5: "x", Name: "FILE4676", Type: "image/png", Size: 1, URL: "https://remote.example/f.png", Properties: []byte("{}"), RequestHeaders: []byte("{}")}
	create(file)
	note := &model.Note{ID: newID(), UserID: other, Text: &noteText, Visibility: "public"}
	create(note)
	mine := &model.Note{ID: newID(), UserID: me, Text: &myText, Visibility: "public"}
	create(mine)
	channel := &model.Channel{ID: newID(), Name: "CHANNEL4676", UserID: &other, Color: "#fff"}
	create(channel)
	// 消えたファイルの ID も持たせる。欠けるのは行が無い分だけで、失敗にはしない。
	draft := &model.NoteDraft{ID: newID(), UserID: me, Text: &hello, Visibility: "public", FileIDs: model.StringArray{"a000000000467699", file.ID}, ReplyID: &note.ID, RenoteID: &mine.ID, ChannelID: &channel.ID}
	create(draft)
	// 返信先と引用元のどちらを読めなくても失敗することを、別々に確かめる。
	replyDraft := &model.NoteDraft{ID: newID(), UserID: "pcb", Text: &hello, Visibility: "public", ReplyID: &note.ID}
	create(replyDraft)
	renoteDraft := &model.NoteDraft{ID: newID(), UserID: "pcc", Text: &hello, Visibility: "public", RenoteID: &mine.ID}
	create(renoteDraft)
	clips := map[string]*model.Clip{}
	for _, u := range []string{"pcc", "pcd", "pce"} {
		clips[u] = &model.Clip{ID: newID(), UserID: u, Name: "clip", IsPublic: true}
		create(clips[u])
	}
	create(&model.ClipNote{ID: newID(), ClipID: clips["pce"].ID, NoteID: note.ID})
	create(&model.ClipFavorite{ID: newID(), UserID: me, ClipID: clips["pcc"].ID})
	create(&model.ClipFavorite{ID: newID(), UserID: me, ClipID: clips["pcd"].ID})
	// gallery/featured の順位は、作ったばかりの投稿へのいいねだけを数える。
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	post := &model.GalleryPost{ID: idGen.Generate(now), UpdatedAt: now, Title: "theirs", UserID: other, FileIDs: model.StringArray{file.ID}}
	create(post)
	myPost := &model.GalleryPost{ID: newID(), UpdatedAt: now, Title: "mine", UserID: me, FileIDs: model.StringArray{file.ID}}
	create(myPost)
	require.Equal(t, http.StatusNoContent, postJSON(t, srv, "/api/gallery/posts/like", token(me), map[string]any{"postId": post.ID}).Code)
	t.Cleanup(func() { db.Where(`"userId" = ?`, me).Delete(&model.GalleryLike{}) })
	flash := &model.Flash{ID: newID(), UpdatedAt: now, Title: "flash4676", UserID: "pcf", Script: "x", Visibility: "public", LikedCount: 1}
	create(flash)
	create(&model.FlashLike{ID: newID(), UserID: me, FlashID: flash.ID})
	create(&model.Flash{ID: newID(), UpdatedAt: now, Title: "other", UserID: "pcg", Script: "x", Visibility: "public"})
	create(&model.Page{ID: newID(), UserID: other, Title: "p", Name: "p4676", Visibility: "public", LikedCount: 3, UpdatedAt: now, Content: []byte("[]"), Variables: []byte("[]"), Font: "serif"})
	require.Equal(t, http.StatusNoContent, postJSON(t, srv, "/api/notes/reactions/create", token("pch"), map[string]any{"noteId": mine.ID, "reaction": "👍"}).Code)

	type body = map[string]any
	unread := func() float64 {
		t.Helper()
		var resp struct {
			N float64 `json:"unreadNotificationsCount"`
		}
		rec := postJSON(t, srv, "/api/i", token(me), body{})
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp.N
	}
	// 通知はリアクションの応答の後に作られる。
	require.Eventually(t, func() bool { return unread() == 1 }, 10*time.Second, 50*time.Millisecond)

	for _, tt := range []struct {
		path, table string
		body        body
		want        string // 障害の無いときの応答に含まれる中身
		as          string // 呼ぶ利用者。空なら me
	}{
		// 1件だけ引く利用者は、ほかの項目より先に当てる。
		{path: "clips/show", table: "user", body: body{"clipId": clips["pcc"].ID}, want: `"u_pcc"`},
		{path: "users/clips", table: "user", body: body{"userId": "pcd"}, want: `"u_pcd"`},
		{path: "notes/clips", table: "user", body: body{"noteId": note.ID}, want: `"u_pce"`},
		{path: "users/flashs", table: "user", body: body{"userId": "pcg"}, want: `"u_pcg"`},
		{path: "clips/my-favorites", table: "user", want: `"u_pcc"`},
		{path: "notes/drafts/list", table: "drive_file", want: `"FILE4676"`},
		{path: "notes/drafts/list", table: "note", want: noteText, as: replyDraft.UserID},
		{path: "notes/drafts/list", table: "note", want: myText, as: renoteDraft.UserID},
		{path: "notes/drafts/list", table: "channel", want: `"CHANNEL4676"`},
		{path: "gallery/posts/show", table: "drive_file", body: body{"postId": post.ID}, want: `"FILE4676"`},
		{path: "gallery/posts", table: "drive_file", want: `"FILE4676"`},
		{path: "gallery/popular", table: "drive_file", want: `"FILE4676"`},
		{path: "gallery/featured", table: "drive_file", want: `"FILE4676"`},
		{path: "i/gallery/posts", table: "drive_file", want: `"FILE4676"`},
		{path: "i/gallery/likes", table: "drive_file", want: `"FILE4676"`},
		{path: "users/gallery/posts", table: "drive_file", body: body{"userId": other}, want: `"FILE4676"`},
		{path: "flash/show", table: "user", body: body{"flashId": flash.ID}, want: `"u_pcf"`},
		{path: "flash/featured", table: "user", want: `"u_pcf"`},
		{path: "flash/search", table: "user", body: body{"query": "flash4676"}, want: `"u_pcf"`},
		{path: "flash/my-likes", table: "user", want: `"u_pcf"`},
		{path: "pages/featured", table: "user", want: `"u_pcb"`},
		{path: "i/notifications", table: "user", body: body{"markAsRead": false}, want: `"u_pch"`},
		{path: "i/notifications", table: "note", body: body{"markAsRead": false}, want: myText},
		{path: "i/notifications-grouped", table: "user", body: body{"markAsRead": false}, want: `"u_pch"`},
		{path: "i/notifications-grouped", table: "note", body: body{"markAsRead": false}, want: myText},
	} {
		t.Run(tt.path+" "+tt.table, func(t *testing.T) {
			if tt.as == "" {
				tt.as = me
			}
			// 認証の読み取りを先に済ませ、障害を中身の読み取りだけに当てる。
			require.Equal(t, http.StatusOK, postJSON(t, srv, "/api/i", token(tt.as), body{}).Code)
			if tt.body == nil {
				tt.body = body{}
			}
			reads.fail(tt.table)
			t.Cleanup(reads.stop)
			// 障害を先に流す。正常な応答を先に返すと、キャッシュに隠れる。
			failed := postJSON(t, srv, "/api/"+tt.path, token(tt.as), tt.body)
			reads.stop()
			require.Positive(t, reads.hits.Load(), "no read of %s failed", tt.table)
			assert.Equal(t, http.StatusInternalServerError, failed.Code, failed.Body.String())
			assert.Contains(t, failed.Body.String(), "INTERNAL_ERROR")

			ok := postJSON(t, srv, "/api/"+tt.path, token(tt.as), tt.body)
			assert.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
			assert.Contains(t, ok.Body.String(), tt.want)
		})
	}

	// 見せていない通知を既読にしない。
	for _, path := range []string{"i/notifications", "i/notifications-grouped"} {
		for _, table := range []string{"user", "note"} {
			t.Run(path+" stays unread without "+table, func(t *testing.T) {
				require.InDelta(t, 1, unread(), 0)
				reads.fail(table)
				failed := postJSON(t, srv, "/api/"+path, token(me), body{})
				reads.stop()
				require.Equal(t, http.StatusInternalServerError, failed.Code, failed.Body.String())
				assert.InDelta(t, 1, unread(), 0)
			})
		}
	}

	// 保存した後の応答は、中身を読めなくても失敗にしない。
	for _, table := range []string{"drive_file", "note", "channel"} {
		t.Run("notes/drafts/update answers without "+table, func(t *testing.T) {
			require.Equal(t, http.StatusOK, postJSON(t, srv, "/api/i", token(me), body{}).Code)
			text := "saved without " + table
			reads.fail(table)
			rec := postJSON(t, srv, "/api/notes/drafts/update", token(me), body{"draftId": draft.ID, "text": text})
			reads.stop()
			require.Positive(t, reads.hits.Load())
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var got model.NoteDraft
			require.NoError(t, db.First(&got, `"id" = ?`, draft.ID).Error)
			assert.Equal(t, text, *got.Text)
			assert.Equal(t, draft.FileIDs, got.FileIDs)
		})
	}
	t.Run("gallery/posts/update answers without drive_file", func(t *testing.T) {
		require.Equal(t, http.StatusOK, postJSON(t, srv, "/api/i", token(me), body{}).Code)
		reads.fail("drive_file")
		rec := postJSON(t, srv, "/api/gallery/posts/update", token(me), body{"postId": myPost.ID, "title": "renamed"})
		reads.stop()
		require.Positive(t, reads.hits.Load())
		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"renamed"`)
	})

	// 作成は、保存の前にも同じ表を読んで確かめるので、行を書いた後から失敗させる。
	var failAfterInsert string
	require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:fail_4676", func(tx *gorm.DB) {
		if failAfterInsert != "" && (tx.Statement.Table == "note_draft" || tx.Statement.Table == "gallery_post") {
			reads.fail(failAfterInsert)
		}
	}))
	for _, tt := range []struct {
		path, table string
		body        body
		row         any
	}{
		{"notes/drafts/create", "note", body{"text": "created4676", "replyId": note.ID}, &model.NoteDraft{}},
		{"notes/drafts/create", "drive_file", body{"text": "created4676", "fileIds": []string{file.ID}}, &model.NoteDraft{}},
		{"gallery/posts/create", "drive_file", body{"title": "created4676", "fileIds": []string{file.ID}}, &model.GalleryPost{}},
	} {
		t.Run(tt.path+" answers without "+tt.table, func(t *testing.T) {
			require.Equal(t, http.StatusOK, postJSON(t, srv, "/api/i", token(me), body{}).Code)
			count := func() (n int64) {
				require.NoError(t, db.Model(tt.row).Where(`"userId" = ?`, me).Count(&n).Error)
				return n
			}
			before := count()
			failAfterInsert = tt.table
			rec := postJSON(t, srv, "/api/"+tt.path, token(me), tt.body)
			failAfterInsert = ""
			reads.stop()
			require.Positive(t, reads.hits.Load())
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "created4676")
			assert.Equal(t, before+1, count())
		})
	}
	t.Cleanup(func() {
		db.Where(`"userId" = ?`, me).Delete(&model.NoteDraft{})
		db.Where(`"userId" = ?`, me).Delete(&model.GalleryPost{})
	})

	// 無い利用者の一覧は、今までどおり空。
	for _, path := range []string{"users/clips", "users/flashs"} {
		t.Run(path+" of a missing user", func(t *testing.T) {
			rec := postJSON(t, srv, "/api/"+path, "", body{"userId": "a000000000467698"})
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.JSONEq(t, `[]`, rec.Body.String())
		})
	}
}
