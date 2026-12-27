package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/core/ugcvisibility"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubFeedUsers struct{ users map[string]*model.User }

func (s stubFeedUsers) FindLocalByUsername(username string) (*model.User, error) {
	u, ok := s.users[username]
	if !ok {
		// **repository の sentinel を返す。** `echo.ErrNotFound` は HTTP の
		// error で、`repository.IsNotFound` では判定できない (#2792)。
		return nil, repository.ErrNotFound
	}
	return u, nil
}

type stubFeedNotes struct {
	notes []*model.Note
	err   error
}

func (s stubFeedNotes) ListPublicNotesForFeed(_ string, limit int) ([]*model.Note, error) {
	if s.err != nil {
		return nil, s.err
	}
	if len(s.notes) > limit {
		return s.notes[:limit], nil
	}
	return s.notes, nil
}

func strp(s string) *string { return &s }

func newFeedTestHandler(notes []*model.Note) *feedHandler {
	name := "Alice"
	return &feedHandler{
		baseURL: "https://example.test",
		host:    "example.test",
		users: stubFeedUsers{users: map[string]*model.User{
			"alice": {ID: "u1", Username: "alice", Name: &name, NotesCount: 5, FollowingCount: 2, FollowersCount: 3},
		}},
		notes:     stubFeedNotes{notes: notes},
		parseTime: func(string) (time.Time, error) { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), nil },
		profiles: func(string) (*model.UserProfile, error) {
			return &model.UserProfile{FollowingVisibility: "public", FollowersVisibility: "public"}, nil
		},
		avatarURL: func(*model.User) string { return "https://example.test/avatar.png" },
		toHTML:    func(text, _ string, _ []string) string { return "<p>" + text + "</p>" },
	}
}

func doFeedReq(t *testing.T, h func(*echo.Context, string) error, user string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
	if err := h(c, user); err != nil {
		var he *echo.HTTPError
		if ok := asHTTPError(err, &he); ok {
			rec.Code = he.Code
			return rec
		}
		t.Fatal(err)
	}
	return rec
}

func asHTTPError(err error, out **echo.HTTPError) bool {
	he, ok := err.(*echo.HTTPError)
	if ok {
		*out = he
	}
	return ok
}

func sampleFeedNotes() []*model.Note {
	return []*model.Note{
		{ID: "n1", UserID: "u1", Text: strp("hello"), Visibility: model.NoteVisibilityPublic},
	}
}

func TestFeed_RSS(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	rec := doFeedReq(t, h.RSS, "alice")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/rss+xml; charset=utf-8", rec.Header().Get(echo.HeaderContentType))
	body := rec.Body.String()
	assert.Contains(t, body, "<rss version=\"2.0\">")
	assert.Contains(t, body, "<title>Alice (@alice@example.test)</title>")
	assert.Contains(t, body, "https://example.test/notes/n1")
	assert.Contains(t, body, "5 Notes, 2 Following, 3 Followers")
}

func TestFeed_Atom(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	rec := doFeedReq(t, h.Atom, "alice")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/atom+xml; charset=utf-8", rec.Header().Get(echo.HeaderContentType))
	body := rec.Body.String()
	assert.Contains(t, body, "http://www.w3.org/2005/Atom")
	assert.Contains(t, body, "<id>https://example.test/@alice</id>")
	assert.Contains(t, body, "2026-01-02T03:04:05Z")
}

func TestFeed_JSON(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	rec := doFeedReq(t, h.JSON, "alice")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json; charset=utf-8", rec.Header().Get(echo.HeaderContentType))

	var doc map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	assert.Equal(t, "https://jsonfeed.org/version/1.1", doc["version"])
	assert.Equal(t, "https://example.test/@alice", doc["home_page_url"])
	items, _ := doc["items"].([]any)
	require.Len(t, items, 1)
	item := items[0].(map[string]any)
	assert.Equal(t, "https://example.test/notes/n1", item["url"])
	assert.Equal(t, "<p>hello</p>", item["content_html"])
}

// TestFeed_PassesMentionedRemoteUsers checks that the note's
// mentionedRemoteUsers column reaches toHTML, as upstream FeedService passes
// it to MfmService.toHtml.
func TestFeed_PassesMentionedRemoteUsers(t *testing.T) {
	notes := sampleFeedNotes()
	notes[0].MentionedRemoteUsers = `[{"uri":"https://remote.example/users/1","username":"bob","host":"remote.example"}]`
	h := newFeedTestHandler(notes)
	notes[0].Emojis = model.StringArray{"blob"}
	var got string
	var gotEmojis []string
	h.toHTML = func(_, mentionedRemoteUsers string, emojis []string) string {
		got, gotEmojis = mentionedRemoteUsers, emojis
		return ""
	}
	rec := doFeedReq(t, h.JSON, "alice")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, notes[0].MentionedRemoteUsers, got)
	assert.Equal(t, []string{"blob"}, gotEmojis)
}

// TestFeedNoteHTML checks that the feed's HTML links a remote mention to the
// url in the mentionedRemoteUsers column and an unknown one to this server.
func TestFeedNoteHTML(t *testing.T) {
	toHTML := feedNoteHTML("example.test")
	got := toHTML("@bob@remote.example @carol@other.example",
		`[{"uri":"https://remote.example/users/1","url":"https://remote.example/@bob","username":"bob","host":"remote.example"}]`, nil)
	assert.Equal(t,
		`<a href="https://remote.example/@bob" class="u-url mention">@bob@remote.example</a> `+
			`<a href="https://example.test/@carol@other.example" class="u-url mention">@carol@other.example</a>`,
		got)

	// ノートに保存した絵文字で読む。連合の content と同じく、後ろは URL になる (#4604)
	got = toHTML(":blob:https://e.example/@bob", "[]", []string{"blob"})
	assert.Equal(t, "\u200b:blob:\u200b"+`<a href="https://e.example/@bob">https://e.example/@bob</a>`, got)
}

// 存在しないユーザーは 404。upstream も同じ。
func TestFeed_UnknownUserIs404(t *testing.T) {
	h := newFeedTestHandler(nil)
	for _, fn := range []func(*echo.Context, string) error{h.RSS, h.Atom, h.JSON} {
		rec := doFeedReq(t, fn, "nobody")
		assert.Equal(t, http.StatusNotFound, rec.Code)
	}
}

// ノートが 1 件も無くても 200 で空のフィードを返す (upstream 同様)。
func TestFeed_EmptyNotesStillServes(t *testing.T) {
	h := newFeedTestHandler(nil)
	rec := doFeedReq(t, h.RSS, "alice")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "<rss version=\"2.0\">")
}

// A failed read is a 500, not an empty feed or counts shown as public (#4581).
func TestFeed_ReadFailuresAre500(t *testing.T) {
	dbErr := errors.New("db down")
	t.Run("notes", func(t *testing.T) {
		h := newFeedTestHandler(nil)
		h.notes = stubFeedNotes{err: dbErr}
		assert.Equal(t, http.StatusInternalServerError, doFeedReq(t, h.RSS, "alice").Code)
	})
	t.Run("profile", func(t *testing.T) {
		h := newFeedTestHandler(sampleFeedNotes())
		h.profiles = func(string) (*model.UserProfile, error) { return nil, dbErr }
		assert.Equal(t, http.StatusInternalServerError, doFeedReq(t, h.Atom, "alice").Code)
	})
	t.Run("missing profile is not a failure", func(t *testing.T) {
		h := newFeedTestHandler(sampleFeedNotes())
		h.profiles = func(string) (*model.UserProfile, error) { return nil, nil }
		assert.Equal(t, http.StatusOK, doFeedReq(t, h.JSON, "alice").Code)
	})
}

// Each entry carries the first image of its note, in the element upstream's
// feed library uses for every format (#4581).
func TestFeed_AttachedImage(t *testing.T) {
	webpURL, webpType := "https://example.test/files/webpublic?a=1&b=2", "image/webp"
	rows := map[string]*model.DriveFile{
		"txt":   {ID: "txt", Type: "text/plain", URL: "https://example.test/files/txt"},
		"photo": {ID: "photo", Type: "image/jpeg", URL: "https://example.test/files/original", WebpublicURL: &webpURL, WebpublicType: &webpType},
		"png":   {ID: "png", Type: "image/png", URL: "/files/png"},
	}
	var asked [][]string
	newHandler := func() *feedHandler {
		h := newFeedTestHandler([]*model.Note{
			{ID: "n1", UserID: "u1", Text: strp("a"), FileIDs: model.StringArray{"txt", "photo", "png"}, Visibility: model.NoteVisibilityPublic},
			{ID: "n2", UserID: "u1", Text: strp("b"), FileIDs: model.StringArray{"gone", "png"}, Visibility: model.NoteVisibilityPublic},
			{ID: "n3", UserID: "u1", Text: strp("c"), FileIDs: model.StringArray{"txt"}, Visibility: model.NoteVisibilityPublic},
		})
		h.files = func(ids []string) ([]*model.DriveFile, error) {
			asked = append(asked, ids)
			// DB は並びを保証しないので、添付の順とは逆に返す。
			var out []*model.DriveFile
			for i := len(ids) - 1; i >= 0; i-- {
				if f := rows[ids[i]]; f != nil {
					out = append(out, f)
				}
			}
			return out, nil
		}
		h.fileURL = func(f *model.DriveFile) string { return entity.WebpublicOrOriginalURL(f) }
		return h
	}

	t.Run("rss", func(t *testing.T) {
		asked = nil
		rec := doFeedReq(t, newHandler().RSS, "alice")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Len(t, asked, 1, "the files of all notes must be read at once")
		body := rec.Body.String()
		assert.Contains(t, body, `<enclosure url="https://example.test/files/webpublic?a=1&amp;b=2" length="0" type="image/webp"></enclosure>`)
		assert.Contains(t, body, `<enclosure url="https://example.test/files/png" length="0" type="image/png"></enclosure>`)
		assert.Equal(t, 2, strings.Count(body, "<enclosure "))
	})
	t.Run("atom", func(t *testing.T) {
		rec := doFeedReq(t, newHandler().Atom, "alice")
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		assert.Contains(t, body, `<link href="https://example.test/notes/n1" rel="alternate"></link><link href="https://example.test/files/webpublic?a=1&amp;b=2" rel="enclosure" type="image/webp"></link>`)
		assert.Contains(t, body, `<link href="https://example.test/files/png" rel="enclosure" type="image/png"></link>`)
		assert.Equal(t, 2, strings.Count(body, `rel="enclosure"`))
	})
	t.Run("json", func(t *testing.T) {
		rec := doFeedReq(t, newHandler().JSON, "alice")
		require.Equal(t, http.StatusOK, rec.Code)
		var doc struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
		require.Len(t, doc.Items, 3)
		assert.Equal(t, webpURL, doc.Items[0]["image"])
		assert.Equal(t, "https://example.test/files/png", doc.Items[1]["image"])
		assert.NotContains(t, doc.Items[2], "image")
	})
	t.Run("a malicious type cannot leave the attribute", func(t *testing.T) {
		h := newHandler()
		h.files = func([]string) ([]*model.DriveFile, error) {
			return []*model.DriveFile{{ID: "png", Type: `image/x"><script>`, URL: `https://example.test/"><script>`}}, nil
		}
		for _, serve := range []func(*echo.Context, string) error{h.RSS, h.Atom, h.JSON} {
			assert.NotContains(t, doFeedReq(t, serve, "alice").Body.String(), "<script>")
		}
	})
	t.Run("files that cannot be read fail the feed", func(t *testing.T) {
		h := newHandler()
		h.files = func([]string) ([]*model.DriveFile, error) { return nil, errors.New("db down") }
		assert.Equal(t, http.StatusInternalServerError, doFeedReq(t, h.RSS, "alice").Code)
	})
	t.Run("files of notes left out are not read", func(t *testing.T) {
		h := newHandler()
		h.parseTime = func(id string) (time.Time, error) {
			if id == "n2" {
				return time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), nil
			}
			return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil
		}
		boundary := int(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC).Unix())
		h.users.(stubFeedUsers).users["alice"].MakeNotesHiddenBefore = &boundary
		asked = nil
		rec := doFeedReq(t, h.JSON, "alice")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, [][]string{{"gone", "png"}}, asked)
		assert.Contains(t, rec.Body.String(), "https://example.test/files/png")
		assert.NotContains(t, rec.Body.String(), "webpublic")
	})
}

func TestFeedProfiles(t *testing.T) {
	repo := testutil.NewMockUserRepository()
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1"}
	profiles := feedProfiles(repo)

	p, err := profiles("u1")
	require.NoError(t, err)
	assert.Equal(t, "u1", p.UserID)

	p, err = profiles("missing")
	assert.NoError(t, err)
	assert.Nil(t, p)

	repo.FindProfileErr = errors.New("db down")
	_, err = profiles("u1")
	assert.ErrorIs(t, err, repo.FindProfileErr)
}

// フォロー数の可視性が public でなければ数を伏せる。
func TestFeed_HidesCountsWhenNotPublic(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	h.profiles = func(string) (*model.UserProfile, error) {
		return &model.UserProfile{FollowingVisibility: "private", FollowersVisibility: "followers"}, nil
	}
	rec := doFeedReq(t, h.RSS, "alice")
	assert.Contains(t, rec.Body.String(), "5 Notes, ? Following, ? Followers")
}

// CW 付きノートは summary に出す。
func TestFeed_CWBecomesSummary(t *testing.T) {
	notes := sampleFeedNotes()
	notes[0].CW = strp("注意")
	h := newFeedTestHandler(notes)
	rec := doFeedReq(t, h.Atom, "alice")
	assert.Contains(t, rec.Body.String(), "<summary>注意</summary>")
}

// Echo のルータはセグメント内リテラルを解釈できないので、/@<acct> で受けて
// 拡張子で振り分ける。拡張子が無ければフィードとして扱わない。
func TestFeed_TryServe(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	e := echo.New()

	for _, tc := range []struct {
		acct    string
		handled bool
		ctype   string
	}{
		{"alice.rss", true, "application/rss+xml; charset=utf-8"},
		{"alice.atom", true, "application/atom+xml; charset=utf-8"},
		{"alice.json", true, "application/json; charset=utf-8"},
		{"alice", false, ""},
		{"alice.png", false, ""},
	} {
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
		handled, err := h.TryServe(c, tc.acct)
		require.NoError(t, err, tc.acct)
		assert.Equal(t, tc.handled, handled, tc.acct)
		if tc.handled {
			assert.Equal(t, tc.ctype, rec.Header().Get(echo.HeaderContentType), tc.acct)
		}
	}
}

// 凍結済みの利用者はフィードを配らない。upstream getFeed は
// `isSuspended: false` を lookup 条件に入れており、外れると 404 になる。
func TestFeed_SuspendedUserIs404(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	h.users.(stubFeedUsers).users["alice"].IsSuspended = true
	for _, fn := range []func(*echo.Context, string) error{h.RSS, h.Atom, h.JSON} {
		rec := doFeedReq(t, fn, "alice")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.NotContains(t, rec.Body.String(), "hello")
	}
}

// 「ログインしていないユーザーにコンテンツを見せない」設定の利用者も同様に
// 404。フィードは常に未認証で読めるので、ここが唯一のゲートになる。
func TestFeed_RequireSigninToViewContentsIs404(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	h.users.(stubFeedUsers).users["alice"].RequireSigninToViewContents = true
	for _, fn := range []func(*echo.Context, string) error{h.RSS, h.Atom, h.JSON} {
		rec := doFeedReq(t, fn, "alice")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		// 本文 (MFM→HTML 変換済み) も著者名も 1 文字も出さない。
		body := rec.Body.String()
		assert.NotContains(t, body, "hello")
		assert.NotContains(t, body, "Alice")
	}
}

// TryServe 経由 (= 実際のルーティング経路) でも同じゲートが効く。
// serve() を直接叩くテストだけだと、振り分け側にバイパスがあっても気付けない。
func TestFeed_TryServeAppliesVisibilityGate(t *testing.T) {
	e := echo.New()
	for _, tc := range []struct {
		name  string
		apply func(*model.User)
	}{
		{"suspended", func(u *model.User) { u.IsSuspended = true }},
		{"requireSignin", func(u *model.User) { u.RequireSigninToViewContents = true }},
	} {
		for _, acct := range []string{"alice.rss", "alice.atom", "alice.json"} {
			h := newFeedTestHandler(sampleFeedNotes())
			tc.apply(h.users.(stubFeedUsers).users["alice"])
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
			handled, err := h.TryServe(c, acct)
			assert.True(t, handled, "%s/%s", tc.name, acct)
			var he *echo.HTTPError
			require.True(t, asHTTPError(err, &he), "%s/%s: expected an echo.HTTPError", tc.name, acct)
			assert.Equal(t, http.StatusNotFound, he.Code, "%s/%s", tc.name, acct)
			assert.NotContains(t, rec.Body.String(), "hello", "%s/%s", tc.name, acct)
		}
	}
}

// ゲートを足しても通常の利用者は 200 のまま (= ゲートが広すぎないこと)。
func TestFeed_NormalUserStillServed(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	for _, fn := range []func(*echo.Context, string) error{h.RSS, h.Atom, h.JSON} {
		rec := doFeedReq(t, fn, "alice")
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), "hello")
	}
}

// upstream getFeed と同じく、ugcVisibilityForVisitor が 'none' のときは feed を
// 返さない。'local' / 'all' ではローカル利用者の feed をそのまま返す。
// TryServe (実際のルーティング経路) で 3 形式すべてを見る。
func TestFeed_UGCVisibilityForVisitor(t *testing.T) {
	e := echo.New()
	for _, tc := range []struct {
		policy string
		want   int
	}{
		{ugcvisibility.None, http.StatusNotFound},
		{ugcvisibility.Local, http.StatusOK},
		{ugcvisibility.All, http.StatusOK},
	} {
		for _, acct := range []string{"alice.rss", "alice.atom", "alice.json"} {
			h := newFeedTestHandler(sampleFeedNotes())
			policy := tc.policy
			h.ugcVisibility = func() string { return policy }
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
			handled, err := h.TryServe(c, acct)
			require.True(t, handled, "%s/%s", tc.policy, acct)
			code := rec.Code
			var he *echo.HTTPError
			if asHTTPError(err, &he) {
				code = he.Code
			} else {
				require.NoError(t, err, "%s/%s", tc.policy, acct)
			}
			assert.Equal(t, tc.want, code, "%s/%s", tc.policy, acct)
			if tc.want == http.StatusNotFound {
				assert.NotContains(t, rec.Body.String(), "hello", "%s/%s", tc.policy, acct)
			} else {
				assert.Contains(t, rec.Body.String(), "hello", "%s/%s", tc.policy, acct)
			}
		}
	}
}

// newFeedHandler は受け取った依存を handler に持たせる (#3827)。ugcVisibility を
// 構築子の必須の引数にしたので、起動時の検査 (criticalWiring) は入れ忘れを見なく
// なった。構築子が引数を捨てても build は通るので、ここで固定する。func の欄は
// 呼んで、渡した関数が呼ばれることで確かめる。
func TestNewFeedHandlerKeepsDependencies(t *testing.T) {
	users := &stubFeedUsers{}
	notes := &stubFeedNotes{}
	rules := notedelivery.NewForServer("https://local.example")
	var called []string
	h := newFeedHandler("https://local.example", "local.example", users, notes,
		func(string) (time.Time, error) { called = append(called, "parseTime"); return time.Time{}, nil },
		func() string { called = append(called, "ugcVisibility"); return "none" },
		func(string) (*model.UserProfile, error) { called = append(called, "profiles"); return nil, nil },
		func(*model.User) string { called = append(called, "avatarURL"); return "" },
		func([]string) ([]*model.DriveFile, error) { called = append(called, "files"); return nil, nil },
		func(*model.DriveFile) string { called = append(called, "fileURL"); return "" },
		func(string, string, []string) string { called = append(called, "toHTML"); return "" },
		rules)
	assert.Same(t, rules, h.noteDelivery)
	assert.Equal(t, "https://local.example", h.baseURL)
	assert.Equal(t, "local.example", h.host)
	assert.Same(t, users, h.users)
	assert.Same(t, notes, h.notes)
	assert.Nil(t, h.now, "now はテストの seam。構築子は入れない")
	for _, f := range []func(){
		func() { _, _ = h.parseTime("x") },
		func() { _ = h.ugcVisibility() },
		func() { _, _ = h.profiles("u") },
		func() { _ = h.avatarURL(&model.User{}) },
		func() { _, _ = h.files(nil) },
		func() { _ = h.fileURL(nil) },
		func() { _ = h.toHTML("", "", nil) },
	} {
		f()
	}
	assert.Equal(t, []string{"parseTime", "ugcVisibility", "profiles", "avatarURL", "files", "fileURL", "toHTML"}, called)
}

// 本番の組み立てが newFeedHandler へ baseURL と host を取り違えずに渡す (#3827)。
// どちらも string の位置引数なので、入れ替えても build は通り、nil の検査
// (TestBuiltHandlersHaveNoNilDependencies) と上の構築子のテストも通ってしまう。
func TestBuiltFeedHandlerGetsBaseURLAndHost(t *testing.T) {
	srv := newServerWithConfig(t, func(cfg *config.Config) {
		cfg.URL = "https://feed.example"
	})
	feed := srv.builtRouteParts.feed
	require.NotNil(t, feed)
	assert.Equal(t, "https://feed.example", feed.baseURL)
	assert.Equal(t, "feed.example", feed.host)
	// 添付画像は、撮影位置の残る原本ではなく公開用の版を指す (#4581)。
	webpublic := "https://feed.example/files/webpublic"
	assert.Equal(t, webpublic, feed.fileURL(&model.DriveFile{Type: "image/jpeg", URL: "https://feed.example/files/original", WebpublicURL: &webpublic}))
	rows, err := feed.files([]string{"no-such-file"})
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// A local user who deleted their account has no feed, even without the
// suspension flag (#4385).
func TestFeed_DeletedLocalUserIs404(t *testing.T) {
	h := newFeedTestHandler(sampleFeedNotes())
	h.users.(stubFeedUsers).users["alice"].IsDeleted = true
	for _, fn := range []func(*echo.Context, string) error{h.RSS, h.Atom, h.JSON} {
		rec := doFeedReq(t, fn, "alice")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.NotContains(t, rec.Body.String(), "hello")
	}
}
