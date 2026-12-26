package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/elythia-network/elythia/plugin"
	"gorm.io/datatypes"
)

func newSSRTestHandler(t *testing.T) (*ssrMetaHandler, *testutil.MockUserRepository, *testutil.MockNoteRepository) {
	t.Helper()
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x"}
	userRepo := testutil.NewMockUserRepository()
	noteRepo := testutil.NewMockNoteRepository()
	h := newSSRMetaHandler(
		&config.Config{URL: "https://example.test", Host: "example.test"},
		metaRepo, nil, nil, nil, nil,
		ssrMetaDeps{User: userRepo, Note: noteRepo, IDGen: testIDGen(t)}, nil, nil, ssrClientCtx{})

	return h, userRepo, noteRepo
}

func ssrGet(t *testing.T, handler echo.HandlerFunc, path string, params map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodGet, path, nil), rec)
	values := make(echo.PathValues, 0, len(params))
	for k, v := range params {
		values = append(values, echo.PathValue{Name: k, Value: v})
	}
	c.SetPathValues(values)
	require.NoError(t, handler(c))
	return rec
}

// testIDGen returns the default (aidx) generator. drive file の pack が
// createdAt の復元に使う。
func testIDGen(t *testing.T) id.Generator {
	t.Helper()
	g, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	return g
}

func ssrTestUser(id, username string) *model.User {
	return &model.User{ID: id, Username: username, UsernameLower: username, AvatarDecorations: datatypes.JSON([]byte("[]"))}
}

func TestSSRUserPage_EmitsUserMeta(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	userRepo.Users["u1"] = ssrTestUser("u1", "alice")

	rec := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"})

	assert.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `<meta name="misskey:user-username" content="alice">`)
	assert.Contains(t, body, `<meta name="misskey:user-id" content="u1">`)
	assert.Contains(t, body, `<meta property="og:url" content="https://example.test/@alice">`)
}

// 存在しない acct でも 200 で shell を返す (404 にするのは frontend の役目)。
func TestSSRUserPage_UnknownUserStillServesShell(t *testing.T) {
	h, _, _ := newSSRTestHandler(t)

	rec := ssrGet(t, h.UserPage, "/@ghost", map[string]string{"acct": "ghost"})

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "misskey:user-id")
}

// 自ホスト付きの acct は local user として解決する。
func TestSSRUserPage_SelfHostAcctResolvesLocal(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	userRepo.Users["u1"] = ssrTestUser("u1", "alice")

	rec := ssrGet(t, h.UserPage, "/@alice@example.test", map[string]string{"acct": "alice@example.test"})

	assert.Contains(t, rec.Body.String(), `<meta name="misskey:user-id" content="u1">`)
}

func TestSSRNotePage_EmitsNoteMeta(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	text := "hello"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	}

	rec := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"})

	body := rec.Body.String()
	assert.Contains(t, body, `<meta name="misskey:note-id" content="n1">`)
	assert.Contains(t, body, `<meta name="misskey:user-username" content="alice">`)
	assert.Contains(t, body, `<meta property="og:description" content="hello">`)
}

// public でない note は meta を出さない (クローラ / リンク展開に本文を渡さない)。
func TestSSRNotePage_NonPublicNoteHasNoMeta(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	text := "secret"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityFollowers,
	}

	body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

	assert.NotContains(t, body, "misskey:note-id")
	assert.NotContains(t, body, "secret")
}

func TestSSRNotePage_PinnedPublicationExceptionTransitions(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	piningRepo := testutil.NewMockUserNotePiningRepository()
	h.piningRepo = piningRepo
	author := ssrTestUser("u1", "alice")
	hidden := 0
	author.MakeNotesHiddenBefore = &hidden
	userRepo.Users[author.ID] = author
	text := "published by pin"
	n := &model.Note{ID: "n1", UserID: author.ID, User: author, Text: &text, Visibility: model.NoteVisibilityPublic}
	noteRepo.Notes[n.ID] = n

	body := func() string {
		return ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()
	}
	assert.NotContains(t, body(), "misskey:note-id", "ordinary time lockdown remains active before pinning")

	pin := &model.UserNotePining{ID: "p1", UserID: author.ID, NoteID: n.ID}
	require.NoError(t, piningRepo.Create(pin))
	assert.Contains(t, body(), `misskey:note-id`, "current public pin is published to anonymous SSR")

	n.Visibility = model.NoteVisibilityHome
	assert.Contains(t, body(), `misskey:note-id`, "current home pin is also an explicit publication")

	n.Visibility = model.NoteVisibilityFollowers
	assert.NotContains(t, body(), "misskey:note-id", "followers pin never becomes public SSR metadata")

	n.Visibility = model.NoteVisibilityPublic
	author.RequireSigninToViewContents = true
	assert.NotContains(t, body(), "misskey:note-id", "sign-in requirement is never bypassed for anonymous SSR")

	author.RequireSigninToViewContents = false
	require.NoError(t, piningRepo.Delete(pin))
	assert.NotContains(t, body(), "misskey:note-id", "unpin immediately restores the ordinary lockdown")
}

func TestSSRNotePage_UnknownNoteStillServesShell(t *testing.T) {
	h, _, _ := newSSRTestHandler(t)
	rec := ssrGet(t, h.NotePage, "/notes/ghost", map[string]string{"id": "ghost"})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "misskey:note-id")
}

// meta の content は必ず escape する (username は攻撃者が持ち込める)。
func TestSSRMetaTagEscapesContent(t *testing.T) {
	got := metaTag("misskey:user-username", `a"><script>alert(1)</script>`)
	assert.NotContains(t, got, "<script>")
	assert.Contains(t, got, "&lt;script&gt;")
	assert.Contains(t, propertyTag("og:title", `x"y`), "&#34;")
}

func TestSSRDisplayName(t *testing.T) {
	host := "remote.example"
	name := "Alice"
	assert.Equal(t, "@alice", displayName(&model.User{Username: "alice"}))
	assert.Equal(t, "Alice (@alice)", displayName(&model.User{Username: "alice", Name: &name}))
	assert.Equal(t, "@alice@remote.example", displayName(&model.User{Username: "alice", Host: &host}))
}

// remote user のページは noindex を出す (自インスタンスの URL を正規と
// みなされないようにする)。
func TestSSRUserHead_RemoteUserIsNoindex(t *testing.T) {
	host := "remote.example"
	head := userHead(&model.User{ID: "u2", Username: "bob", Host: &host}, nil, false)
	assert.Contains(t, head, `<meta name="robots" content="noindex">`)

	local := userHead(&model.User{ID: "u1", Username: "alice"}, nil, false)
	assert.NotContains(t, local, "noindex")
	assert.Empty(t, userHead(nil, nil, false))
}

// upstream の各 view が profile を見て出す crawler 向けディレクティブ (#2528)。
func TestSSRUserHead_ProfileCrawlerDirectives(t *testing.T) {
	local := &model.User{ID: "u1", Username: "alice"}

	t.Run("noCrawle で noindex", func(t *testing.T) {
		head := userHead(local, &model.UserProfile{UserID: "u1", NoCrawle: true}, false)
		assert.Contains(t, head, `<meta name="robots" content="noindex">`)
	})

	t.Run("preventAiLearning で noimageai / noai", func(t *testing.T) {
		head := userHead(local, &model.UserProfile{UserID: "u1", PreventAiLearning: true}, false)
		assert.Contains(t, head, `<meta name="robots" content="noimageai">`)
		assert.Contains(t, head, `<meta name="robots" content="noai">`)
		// 学習拒否そのものは index を妨げない
		assert.NotContains(t, head, `content="noindex"`)
	})

	t.Run("どちらも false なら robots を出さない", func(t *testing.T) {
		head := userHead(local, &model.UserProfile{UserID: "u1"}, false)
		assert.NotContains(t, head, `name="robots"`)
	})

	t.Run("forceNoindex はページ側の条件 (renote) 用", func(t *testing.T) {
		head := userHead(local, &model.UserProfile{UserID: "u1"}, true)
		assert.Contains(t, head, `<meta name="robots" content="noindex">`)
	})
}

func TestPrefersHTML(t *testing.T) {
	e := echo.New()
	newCtx := func(accept string) *echo.Context {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if accept != "" {
			req.Header.Set(echo.HeaderAccept, accept)
		}
		return e.NewContext(req, httptest.NewRecorder())
	}
	assert.True(t, prefersHTML(newCtx("")), "Accept 無しは HTML 扱い")
	assert.True(t, prefersHTML(newCtx("text/html, */*")))
	assert.True(t, prefersHTML(newCtx("*/*")))
	assert.False(t, prefersHTML(newCtx("application/activity+json")))
	assert.False(t, prefersHTML(newCtx(`application/ld+json; profile="https://www.w3.org/ns/activitystreams"`)))
}

// repo が未配線でも panic せず shell を返す。
func TestSSRHandlers_NilReposServeShell(t *testing.T) {
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x"}
	h := newSSRMetaHandler(&config.Config{URL: "https://example.test"}, metaRepo, nil, nil, nil, nil, ssrMetaDeps{IDGen: testIDGen(t)}, nil, nil, ssrClientCtx{})

	for name, handler := range map[string]echo.HandlerFunc{
		"user":    h.UserPage,
		"page":    h.UserPagePage,
		"note":    h.NotePage,
		"clip":    h.ClipPage,
		"flash":   h.FlashPage,
		"gallery": h.GalleryPage,
	} {
		rec := ssrGet(t, handler, "/", map[string]string{"acct": "alice", "id": "x", "clip": "x", "post": "x", "page": "p"})
		assert.Equal(t, http.StatusOK, rec.Code, name)
	}
}

// permalink が自前の OGP を出すとき、shell 側の既定 OGP は出さないこと (#2527)。
//
// 両方出すと 1 ページに og:title / og:url / og:type が 2 つ並ぶ。OGP のパーサは
// 先頭を採用するのが一般的なので、ノートを共有しても著者名でなくインスタンス名が
// 出てしまう (本番で実際にそうなっていた)。upstream は base.tsx の `ogSlot` ごと
// 差し替えるので重複しない。
func TestSSRNotePage_DoesNotDuplicateShellOG(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	text := "hello"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	}

	body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

	assert.Equal(t, 1, strings.Count(body, `property="og:title"`))
	assert.Equal(t, 1, strings.Count(body, `property="og:url"`))
	assert.Equal(t, 1, strings.Count(body, `property="og:type"`))
	assert.Equal(t, 1, strings.Count(body, `property="og:description"`))
	// note 側の値が残っていること (shell 側を消した結果 note の分まで消えていない)
	assert.Contains(t, body, `<meta property="og:type" content="article">`)
	assert.Contains(t, body, `<meta property="og:url" content="https://example.test/notes/n1">`)
	// site_name / instance_url は upstream でも ogSlot の外なので残る
	assert.Contains(t, body, `<meta property="og:site_name"`)
	assert.Contains(t, body, `<meta property="instance_url"`)
}

// 対象が見つからないページは素の shell を返すので、shell 側の既定 OGP は残る。
func TestSSRNotePage_UnknownNoteKeepsShellOG(t *testing.T) {
	h, _, _ := newSSRTestHandler(t)

	body := ssrGet(t, h.NotePage, "/notes/ghost", map[string]string{"id": "ghost"}).Body.String()

	assert.Contains(t, body, `<meta property="og:type" content="website">`)
	assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
}

// permalink では shell 側の「インスタンスの」description も出さない (#2527)。
//
// upstream は note ページの `desc` をノート要約に差し替えるので、インスタンス
// 説明が note の description として出ることはない。mk-go はページ固有の
// description をまだ持たないため、誤った値を出すよりは出さない方に倒す。
func TestSSRNotePage_DoesNotEmitInstanceDescription(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	metaRepo := testutil.NewMockMetaRepository()
	instanceDesc := "インスタンスの説明"
	metaRepo.Meta = &model.Meta{ID: "x", Description: &instanceDesc}
	h.metaRepo = metaRepo

	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	text := "hello"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	}

	body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

	assert.NotContains(t, body, `<meta name="description" content="`+instanceDesc+`">`)
	assert.Contains(t, body, `<meta property="og:description" content="hello">`)

	// 素の shell (対象なし) では従来どおり出る。
	shell := ssrGet(t, h.NotePage, "/notes/ghost", map[string]string{"id": "ghost"}).Body.String()
	assert.Contains(t, shell, `<meta name="description" content="`+instanceDesc+`">`)
}

// upstream user.tsx / note.tsx の metaSlot が出す rel=alternate / rel=me (#2528)。
func TestSSRUserPage_AlternateAndMeLinks(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	userRepo.Profiles["u1"] = &model.UserProfile{
		UserID: "u1",
		Fields: datatypes.JSON([]byte(`[{"name":"web","value":"https://alice.example"},{"name":"pronoun","value":"they/them"}]`)),
	}

	body := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()

	assert.Contains(t, body, `<link rel="alternate" type="application/activity+json" href="https://example.test/users/u1">`)
	// URL でない field は rel=me にしない (所有証明に使われるので混ぜない)
	assert.Contains(t, body, `<link rel="me" href="https://alice.example">`)
	assert.NotContains(t, body, "they/them")
}

// sub パス (`/@alice/following` 等) では alternate を出さない。AP actor の
// 正規 URL は `/@alice` の方なので、サブページに同じ alternate を並べない。
func TestSSRUserPage_SubPathHasNoAlternate(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	userRepo.Users["u1"] = ssrTestUser("u1", "alice")

	body := ssrGet(t, h.UserPage, "/@alice/following",
		map[string]string{"acct": "alice", "sub": "following"}).Body.String()

	assert.NotContains(t, body, `rel="alternate"`)
	assert.Contains(t, body, `<meta name="misskey:user-id" content="u1">`)
}

// remote user は自分の URI を、local user は自インスタンスの AP URL を出す。
func TestSSRUserPage_RemoteUserAlternateUsesURI(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	// 既定の `local` ではリモートユーザーの meta を出さないので、
	// ここでは全公開のインスタンスを想定する (#2533)。
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x", UgcVisibilityForVisitor: "all"}
	h.metaRepo = metaRepo
	host := "remote.example"
	uri := "https://remote.example/users/9"
	profileURL := "https://remote.example/@bob"
	bob := ssrTestUser("u2", "bob")
	bob.Host = &host
	bob.URI = &uri
	userRepo.Users["u2"] = bob
	userRepo.Profiles["u2"] = &model.UserProfile{UserID: "u2", URL: &profileURL}

	body := ssrGet(t, h.UserPage, "/@bob@remote.example",
		map[string]string{"acct": "bob@remote.example"}).Body.String()

	assert.Contains(t, body, `<link rel="alternate" type="application/activity+json" href="`+uri+`">`)
	assert.Contains(t, body, `<link rel="alternate" type="text/html" href="`+profileURL+`">`)
	// remote user に自インスタンスの AP URL を主張させない
	assert.NotContains(t, body, `href="https://example.test/users/u2"`)
}

func TestSSRNotePage_AlternateAndRenoteNoindex(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	text := "hello"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	}
	renoteID := "n1"
	noteRepo.Notes["n2"] = &model.Note{
		ID: "n2", UserID: "u1", User: alice, RenoteID: &renoteID,
		Visibility: model.NoteVisibilityPublic,
	}

	plain := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()
	assert.Contains(t, plain, `<link rel="alternate" type="application/activity+json" href="https://example.test/notes/n1">`)
	assert.NotContains(t, plain, `content="noindex"`)

	// upstream note.tsx は isRenotePacked (renoteId != null) で noindex。
	// 引用も対象で、他人の投稿を写した URL を検索対象にしない。
	renote := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
	assert.Contains(t, renote, `<meta name="robots" content="noindex">`)
}

// federation を切っているインスタンスでは AP の URI を広告しない。
func TestSSRPages_NoAlternateWhenFederationDisabled(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x", Federation: "none"}
	h.metaRepo = metaRepo
	userRepo.Users["u1"] = ssrTestUser("u1", "alice")

	body := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()

	assert.NotContains(t, body, `rel="alternate"`)
}

// note ページの OGP が upstream views/note.tsx の ogBlock と揃うこと (#2528)。
func TestSSRNotePage_MediaOpenGraph(t *testing.T) {
	newHandler := func(t *testing.T) (*ssrMetaHandler, *testutil.MockNoteRepository, *testutil.MockDriveFileRepository) {
		t.Helper()
		h, userRepo, noteRepo := newSSRTestHandler(t)
		driveRepo := testutil.NewMockDriveFileRepository()
		h.driveFileRepo = driveRepo
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		return h, noteRepo, driveRepo
	}
	author := func(t *testing.T, h *ssrMetaHandler) *model.User {
		t.Helper()
		u, err := h.userRepo.FindByID("u1")
		require.NoError(t, err)
		return u
	}

	t.Run("画像添付は summary_large_image と og:image", func(t *testing.T) {
		h, noteRepo, driveRepo := newHandler(t)
		driveRepo.Files["f1"] = &model.DriveFile{
			ID: "f1", Type: "image/png", URL: "https://example.test/files/f1.png",
			Properties: datatypes.JSON([]byte(`{"width":800,"height":600}`)),
		}
		text := "写真"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: author(t, h), Text: &text,
			FileIDs: []string{"f1"}, Visibility: model.NoteVisibilityPublic,
		}

		body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

		assert.Contains(t, body, `<meta name="twitter:card" content="summary_large_image">`)
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/files/f1.png">`)
		assert.Contains(t, body, `<meta property="og:image:width" content="800">`)
		assert.Contains(t, body, `<meta property="og:image:height" content="600">`)
		// 添付があると summary に (📎1) が付く
		assert.Contains(t, body, `<meta property="og:description" content="写真 (📎1)">`)
	})

	t.Run("画像が無ければ avatar と summary", func(t *testing.T) {
		h, noteRepo, _ := newHandler(t)
		text := "文字だけ"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: author(t, h), Text: &text,
			Visibility: model.NoteVisibilityPublic,
		}

		body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

		assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
		assert.NotContains(t, body, "summary_large_image")
		// avatar 未設定なら identicon。**絶対 URL** でないとクローラが解決できない
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/identicon/alice">`)
	})

	t.Run("動画は og:video 一式を出す", func(t *testing.T) {
		h, noteRepo, driveRepo := newHandler(t)
		thumb := "https://example.test/files/thumb.webp"
		driveRepo.Files["v1"] = &model.DriveFile{
			ID: "v1", Type: "video/mp4", URL: "https://example.test/files/v1.mp4",
			ThumbnailURL: &thumb,
			Properties:   datatypes.JSON([]byte(`{"width":1920,"height":1080}`)),
		}
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: author(t, h),
			FileIDs: []string{"v1"}, Visibility: model.NoteVisibilityPublic,
		}

		body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

		assert.Contains(t, body, `<meta property="og:video:url" content="https://example.test/files/v1.mp4">`)
		assert.Contains(t, body, `<meta property="og:video:secure_url" content="https://example.test/files/v1.mp4">`)
		assert.Contains(t, body, `<meta property="og:video:type" content="video/mp4">`)
		assert.Contains(t, body, `<meta property="og:video:image" content="`+thumb+`">`)
		assert.Contains(t, body, `<meta property="og:video:width" content="1920">`)
		assert.Contains(t, body, `<meta property="og:video:height" content="1080">`)
		// 画像が無いので card は summary + avatar
		assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
	})

	t.Run("title は <著者> | <インスタンス>", func(t *testing.T) {
		h, noteRepo, _ := newHandler(t)
		metaRepo := testutil.NewMockMetaRepository()
		name := "実験室"
		metaRepo.Meta = &model.Meta{ID: "x", Name: &name}
		h.metaRepo = metaRepo
		text := "hello"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: author(t, h), Text: &text,
			Visibility: model.NoteVisibilityPublic,
		}

		body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

		assert.Contains(t, body, `<title>@alice | 実験室</title>`)
		// description もノートの要約になる (インスタンス説明ではない)
		assert.Contains(t, body, `<meta name="description" content="hello">`)
	})
}

// summary に含める reply / renote は、viewer なしで読めるものだけ。
// upstream は pack 済み note を渡すので非公開は (⛔) に落ちる。ここが緩むと
// permalink から非公開投稿の本文が読めてしまう。
func TestSSRNotePage_SummaryHidesNonPublicAncestors(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice

	secret := "secret followers only"
	noteRepo.Notes["hidden"] = &model.Note{
		ID: "hidden", UserID: "u1", User: alice, Text: &secret,
		Visibility: model.NoteVisibilityFollowers,
	}
	open := "public parent"
	noteRepo.Notes["open"] = &model.Note{
		ID: "open", UserID: "u1", User: alice, Text: &open,
		Visibility: model.NoteVisibilityPublic,
	}
	replyID := "hidden"
	renoteID := "open"
	text := "child"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		ReplyID: &replyID, RenoteID: &renoteID,
		Visibility: model.NoteVisibilityPublic,
	}

	body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

	assert.NotContains(t, body, secret)
	assert.Contains(t, body, "RE: (⛔)")
	assert.Contains(t, body, "RN: public parent")
}

// user / clip / flash / gallery / page の OGP が upstream の各 view と揃うこと (#2528)。
func TestSSRPages_OpenGraph(t *testing.T) {
	t.Run("user", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		name := "アリス"
		bio := "紹介文"
		alice := ssrTestUser("u1", "alice")
		alice.Name = &name
		userRepo.Users["u1"] = alice
		userRepo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Description: &bio}

		body := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()

		assert.Contains(t, body, `<meta property="og:type" content="blog">`)
		assert.Contains(t, body, `<meta property="og:title" content="アリス (@alice)">`)
		assert.Contains(t, body, `<meta property="og:description" content="紹介文">`)
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/identicon/alice">`)
		assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
		// Layout の title は og:title と違って host を付けない
		assert.Contains(t, body, `<title>アリス (@alice) | Elythia</title>`)
		assert.Contains(t, body, `<meta name="description" content="紹介文">`)
	})

	t.Run("user は description が無ければ og:description を出さない", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")

		body := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()

		assert.NotContains(t, body, `property="og:description"`)
		// desc は `?? ''` で渡るので description タグ自体は出る (既定文言)
		assert.Contains(t, body, `<meta name="description" content="`+defaultInstanceDescription+`">`)
	})

	t.Run("clip", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		clipRepo := testutil.NewMockClipRepository()
		desc := "クリップの説明"
		clipRepo.Clips["c1"] = &model.Clip{ID: "c1", UserID: "u1", Name: "まとめ", IsPublic: true, Description: &desc}
		h.clipRepo = clipRepo

		body := ssrGet(t, h.ClipPage, "/clips/c1", map[string]string{"clip": "c1"}).Body.String()

		assert.Contains(t, body, `<meta property="og:title" content="まとめ">`)
		assert.Contains(t, body, `<meta property="og:description" content="クリップの説明">`)
		assert.Contains(t, body, `<meta property="og:url" content="https://example.test/clips/c1">`)
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/identicon/alice">`)
		assert.Contains(t, body, `<title>まとめ | Elythia</title>`)
	})

	t.Run("flash", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		flashRepo := testutil.NewMockFlashRepository()
		flashRepo.Flashes["f1"] = &model.Flash{ID: "f1", UserID: "u1", Title: "ゲーム", Summary: "遊べます"}
		h.flashRepo = flashRepo

		body := ssrGet(t, h.FlashPage, "/play/f1", map[string]string{"id": "f1"}).Body.String()

		assert.Contains(t, body, `<meta property="og:title" content="ゲーム">`)
		assert.Contains(t, body, `<meta property="og:description" content="遊べます">`)
		assert.Contains(t, body, `<meta property="og:url" content="https://example.test/play/f1">`)
		assert.Contains(t, body, `<title>ゲーム | Elythia</title>`)
	})

	// 非公開の Flash は所有者以外に存在しない扱いなので、SSR でも title /
	// summary / id / 作者を出さない。
	t.Run("private flash", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		flashRepo := testutil.NewMockFlashRepository()
		flashRepo.Flashes["f1"] = &model.Flash{ID: "f1", UserID: "u1", Title: "秘密のゲーム", Summary: "秘密の説明", Visibility: "private"}
		h.flashRepo = flashRepo

		body := ssrGet(t, h.FlashPage, "/play/f1", map[string]string{"id": "f1"}).Body.String()

		assert.NotContains(t, body, "秘密のゲーム")
		assert.NotContains(t, body, "秘密の説明")
		assert.NotContains(t, body, "misskey:flash-id")
		assert.NotContains(t, body, "/play/f1")
		assert.NotContains(t, body, "alice")
	})
}

// gallery は sensitive かどうかで展開先に出す画像を変える (upstream
// gallery-post.tsx)。作品そのものを不用意に展開しない。
func TestSSRGalleryPage_SensitiveFallsBackToAvatar(t *testing.T) {
	newHandler := func(t *testing.T, sensitive bool) string {
		t.Helper()
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		driveRepo := testutil.NewMockDriveFileRepository()
		thumb := "https://example.test/files/thumb.webp"
		driveRepo.Files["g1"] = &model.DriveFile{
			ID: "g1", Type: "image/png", URL: "https://example.test/files/g1.png", ThumbnailURL: &thumb,
		}
		h.driveFileRepo = driveRepo
		galleryRepo := testutil.NewMockGalleryRepository()
		galleryRepo.Posts["p1"] = &model.GalleryPost{
			ID: "p1", UserID: "u1", Title: "作品", FileIDs: []string{"g1"}, IsSensitive: sensitive,
		}
		h.galleryRepo = galleryRepo
		return ssrGet(t, h.GalleryPage, "/gallery/p1", map[string]string{"post": "p1"}).Body.String()
	}

	t.Run("通常は作品のサムネイルと summary_large_image", func(t *testing.T) {
		body := newHandler(t, false)
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/files/thumb.webp">`)
		assert.Contains(t, body, `<meta name="twitter:card" content="summary_large_image">`)
		assert.Contains(t, body, `<title>作品 | Elythia</title>`)
	})

	t.Run("sensitive なら avatar と summary", func(t *testing.T) {
		body := newHandler(t, true)
		assert.NotContains(t, body, "thumb.webp")
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/identicon/alice">`)
		assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
	})
}

// reversiSSRRepo は FindByID だけを差し替える test double。ReversiRepository は
// 11 メソッドあるが SSR が使うのは 1 つだけなので、埋め込みで型を満たす
// (未実装メソッドを呼ぶと nil panic するので、使われていないことも担保される)。
type reversiSSRRepo struct {
	repository.ReversiRepository
	games map[string]*model.ReversiGame
}

func (r *reversiSSRRepo) FindByID(id string) (*model.ReversiGame, error) {
	g, ok := r.games[id]
	if !ok {
		return nil, nil
	}
	return g, nil
}

// upstream views/channel.tsx の OGP (#2531)。
func TestSSRChannelPage(t *testing.T) {
	newHandler := func(t *testing.T, ch *model.Channel) *ssrMetaHandler {
		t.Helper()
		h, _, _ := newSSRTestHandler(t)
		chRepo := testutil.NewMockChannelRepository()
		if ch != nil {
			chRepo.Channels[ch.ID] = ch
		}
		h.channelRepo = chRepo
		return h
	}

	t.Run("banner があれば og:image に使う", func(t *testing.T) {
		desc := "チャンネルの説明"
		bannerID := "b1"
		h := newHandler(t, &model.Channel{ID: "ch1", Name: "雑談", Description: &desc, BannerID: &bannerID})
		driveRepo := testutil.NewMockDriveFileRepository()
		driveRepo.Files["b1"] = &model.DriveFile{ID: "b1", Type: "image/png", URL: "https://example.test/files/b1.png"}
		h.driveFileRepo = driveRepo

		body := ssrGet(t, h.ChannelPage, "/channels/ch1", map[string]string{"channel": "ch1"}).Body.String()

		assert.Contains(t, body, `<meta property="og:type" content="website">`)
		assert.Contains(t, body, `<meta property="og:title" content="雑談">`)
		assert.Contains(t, body, `<meta property="og:description" content="チャンネルの説明">`)
		assert.Contains(t, body, `<meta property="og:url" content="https://example.test/channels/ch1">`)
		assert.Contains(t, body, `<meta property="og:image" content="https://example.test/files/b1.png">`)
		assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
		assert.Contains(t, body, `<title>雑談 | Elythia</title>`)
	})

	t.Run("banner も description も無ければ出さない", func(t *testing.T) {
		h := newHandler(t, &model.Channel{ID: "ch1", Name: "雑談"})

		body := ssrGet(t, h.ChannelPage, "/channels/ch1", map[string]string{"channel": "ch1"}).Body.String()

		assert.NotContains(t, body, `property="og:description"`)
		assert.NotContains(t, body, `property="og:image"`)
		assert.NotContains(t, body, `name="twitter:card"`)
	})

	t.Run("存在しないチャンネルは素の shell", func(t *testing.T) {
		h := newHandler(t, nil)

		rec := ssrGet(t, h.ChannelPage, "/channels/ghost", map[string]string{"channel": "ghost"})

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `<meta property="og:type" content="website">`)
		assert.NotContains(t, rec.Body.String(), "/channels/ghost")
	})
}

// upstream views/reversi-game.tsx の OGP (#2531)。
func TestSSRReversiGamePage(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	userRepo.Users["u1"] = ssrTestUser("u1", "alice")
	userRepo.Users["u2"] = ssrTestUser("u2", "bob")
	h.reversiRepo = &reversiSSRRepo{games: map[string]*model.ReversiGame{
		"g1": {ID: "g1", User1ID: "u1", User2ID: "u2"},
	}}

	body := ssrGet(t, h.ReversiGamePage, "/reversi/g/g1", map[string]string{"game": "g1"}).Body.String()

	assert.Contains(t, body, `<meta property="og:type" content="article">`)
	assert.Contains(t, body, `<meta property="og:title" content="alice vs bob">`)
	assert.Contains(t, body, `<meta property="og:description" content="⚫⚪Misskey Reversi⚪⚫">`)
	assert.Contains(t, body, `<meta property="og:url" content="https://example.test/reversi/g/g1">`)
	assert.Contains(t, body, `<meta name="twitter:card" content="summary">`)
	assert.Contains(t, body, `<title>alice vs bob | Elythia</title>`)
}

// upstream views/announcement.tsx の OGP (#2531)。
func TestSSRAnnouncementPage(t *testing.T) {
	newHandler := func(t *testing.T, a *model.Announcement) *ssrMetaHandler {
		t.Helper()
		h, _, _ := newSSRTestHandler(t)
		repo := testutil.NewMockAnnouncementRepository()
		if a != nil {
			repo.Items[a.ID] = a
		}
		h.announceRepo = repo
		return h
	}

	t.Run("画像があれば summary_large_image", func(t *testing.T) {
		img := "https://example.test/files/a1.png"
		h := newHandler(t, &model.Announcement{ID: "a1", Title: "メンテナンス", Text: "明日実施します", ImageURL: &img})

		body := ssrGet(t, h.AnnouncementPage, "/announcements/a1", map[string]string{"id": "a1"}).Body.String()

		assert.Contains(t, body, `<meta property="og:title" content="メンテナンス">`)
		assert.Contains(t, body, `<meta property="og:description" content="明日実施します">`)
		assert.Contains(t, body, `<meta property="og:url" content="https://example.test/announcements/a1">`)
		assert.Contains(t, body, `<meta property="og:image" content="`+img+`">`)
		assert.Contains(t, body, `<meta name="twitter:card" content="summary_large_image">`)
		assert.Contains(t, body, `<title>メンテナンス | Elythia</title>`)
	})

	// 個人宛てのお知らせは permalink で配らない。URL を知っているだけで
	// 他人宛ての内容が読めてはいけない (upstream も userId IS NULL で絞る)。
	t.Run("個人宛ては meta を出さない", func(t *testing.T) {
		uid := "u1"
		secret := "あなた宛ての警告です"
		h := newHandler(t, &model.Announcement{ID: "a1", Title: "個人宛て", Text: secret, UserID: &uid})

		rec := ssrGet(t, h.AnnouncementPage, "/announcements/a1", map[string]string{"id": "a1"})

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.NotContains(t, rec.Body.String(), secret)
		assert.NotContains(t, rec.Body.String(), "個人宛て")
	})
}

// 本文の切り詰めは rune 単位。byte で切ると日本語の途中で壊れた UTF-8 が
// meta に載る。
func TestAnnouncementSummary(t *testing.T) {
	assert.Equal(t, "短い本文", announcementSummary("短い本文"))

	exact := strings.Repeat("あ", 100)
	assert.Equal(t, exact, announcementSummary(exact))

	long := strings.Repeat("あ", 101)
	got := announcementSummary(long)
	assert.Equal(t, strings.Repeat("あ", 100)+"…", got)
	assert.True(t, utf8.ValidString(got))
}

// upstream が `{ noindex: true }` で描いているページ (#2531)。
func TestSSRNoIndexPage(t *testing.T) {
	h, _, _ := newSSRTestHandler(t)

	rec := ssrGet(t, h.NoIndexPage, "/tags/misskey", map[string]string{"tag": "misskey"})

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `<meta name="robots" content="noindex">`)
	// 中身は SPA が描くので shell の既定 OGP はそのまま
	assert.Contains(t, rec.Body.String(), `<meta property="og:type" content="website">`)
}

// permalink は誰でも叩けるので、meta を出す前に「未ログイン訪問者に見せて
// よいか」を判定する (#2533)。ここが素通しだと、未ログインに見せない設定でも
// リンク展開やクローラに本文の要約やプロフィール文が渡る。
func TestSSRVisibilityGate(t *testing.T) {
	setup := func(t *testing.T, ugc string) (*ssrMetaHandler, *testutil.MockUserRepository, *testutil.MockNoteRepository) {
		t.Helper()
		h, userRepo, noteRepo := newSSRTestHandler(t)
		metaRepo := testutil.NewMockMetaRepository()
		metaRepo.Meta = &model.Meta{ID: "x", UgcVisibilityForVisitor: ugc}
		h.metaRepo = metaRepo

		alice := ssrTestUser("u1", "alice")
		userRepo.Users["u1"] = alice
		host := "remote.example"
		bob := ssrTestUser("u2", "bob")
		bob.Host = &host
		userRepo.Users["u2"] = bob

		local := "local note"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: alice, Text: &local,
			Visibility: model.NoteVisibilityPublic,
		}
		remote := "remote note"
		noteRepo.Notes["n2"] = &model.Note{
			ID: "n2", UserID: "u2", User: bob, Text: &remote, UserHost: &host,
			Visibility: model.NoteVisibilityPublic,
		}
		return h, userRepo, noteRepo
	}

	t.Run("none は local も remote も出さない", func(t *testing.T) {
		h, _, _ := setup(t, "none")

		user := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()
		assert.NotContains(t, user, "misskey:user-id")

		note := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()
		assert.NotContains(t, note, "misskey:note-id")
		assert.NotContains(t, note, "local note")
	})

	t.Run("local は remote だけ出さない", func(t *testing.T) {
		h, _, _ := setup(t, "local")

		localUser := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()
		assert.Contains(t, localUser, `<meta name="misskey:user-id" content="u1">`)

		remoteUser := ssrGet(t, h.UserPage, "/@bob@remote.example",
			map[string]string{"acct": "bob@remote.example"}).Body.String()
		assert.NotContains(t, remoteUser, "misskey:user-id")

		localNote := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()
		assert.Contains(t, localNote, `<meta name="misskey:note-id" content="n1">`)

		remoteNote := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
		assert.NotContains(t, remoteNote, "misskey:note-id")
		assert.NotContains(t, remoteNote, "remote note")
	})

	t.Run("all は両方出す", func(t *testing.T) {
		h, _, _ := setup(t, "all")

		remoteUser := ssrGet(t, h.UserPage, "/@bob@remote.example",
			map[string]string{"acct": "bob@remote.example"}).Body.String()
		assert.Contains(t, remoteUser, `<meta name="misskey:user-id" content="u2">`)

		remoteNote := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
		assert.Contains(t, remoteNote, `<meta name="misskey:note-id" content="n2">`)
	})

	// DB の既定値は 'local'。未設定の meta で全部消えると新規インスタンスの
	// OGP が丸ごと死ぬので、未知の値は 'local' として扱う。
	t.Run("未設定は local 扱い", func(t *testing.T) {
		h, _, _ := setup(t, "")

		localUser := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()
		assert.Contains(t, localUser, `<meta name="misskey:user-id" content="u1">`)

		remoteUser := ssrGet(t, h.UserPage, "/@bob@remote.example",
			map[string]string{"acct": "bob@remote.example"}).Body.String()
		assert.NotContains(t, remoteUser, "misskey:user-id")
	})

	t.Run("sub パスと page も同じゲートを通る", func(t *testing.T) {
		h, _, _ := setup(t, "none")

		sub := ssrGet(t, h.UserPage, "/@alice/following",
			map[string]string{"acct": "alice", "sub": "following"}).Body.String()
		assert.NotContains(t, sub, "misskey:user-id")

		page := ssrGet(t, h.UserPagePage, "/@alice/pages/x",
			map[string]string{"acct": "alice", "page": "x"}).Body.String()
		assert.NotContains(t, page, "misskey:user-id")
	})
}

// 凍結ユーザーのプロフィールは meta を出さない (upstream の検索条件
// `isSuspended: false` 相当)。
func TestSSRUserPage_SuspendedUserHasNoMeta(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	alice.IsSuspended = true
	userRepo.Users["u1"] = alice

	body := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()

	assert.NotContains(t, body, "misskey:user-id")
	assert.Contains(t, body, `<meta property="og:type" content="website">`)
}

// 投稿者が「ログインしないと見せない」設定なら、ノートの meta も出さない
// (upstream note ハンドラの `!note.user.requireSigninToViewContents`)。
func TestSSRNotePage_RequireSigninUserHasNoMeta(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	alice.RequireSigninToViewContents = true
	userRepo.Users["u1"] = alice
	text := "signin required"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	}

	body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

	assert.NotContains(t, body, "misskey:note-id")
	assert.NotContains(t, body, text)
}

// permalink ごとの Cache-Control と X-Robots-Tag が upstream と揃うこと (#2534)。
func TestSSRPages_HTTPHeaders(t *testing.T) {
	t.Run("note は 15 秒", func(t *testing.T) {
		h, userRepo, noteRepo := newSSRTestHandler(t)
		alice := ssrTestUser("u1", "alice")
		userRepo.Users["u1"] = alice
		text := "hello"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: alice, Text: &text,
			Visibility: model.NoteVisibilityPublic,
		}

		rec := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"})

		assert.Equal(t, "public, max-age=15", rec.Header().Get("Cache-Control"))
	})

	t.Run("preventAiLearning で X-Robots-Tag が出る", func(t *testing.T) {
		h, userRepo, noteRepo := newSSRTestHandler(t)
		alice := ssrTestUser("u1", "alice")
		userRepo.Users["u1"] = alice
		userRepo.Profiles["u1"] = &model.UserProfile{UserID: "u1", PreventAiLearning: true}
		text := "hello"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: alice, Text: &text,
			Visibility: model.NoteVisibilityPublic,
		}

		rec := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"})

		assert.Equal(t, []string{"noimageai", "noai"}, rec.Header().Values("X-Robots-Tag"))
		// meta 版も残る (HTML を解析するクローラ向け)
		assert.Contains(t, rec.Body.String(), `<meta name="robots" content="noai">`)
	})

	t.Run("設定していなければ X-Robots-Tag は出ない", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		userRepo.Profiles["u1"] = &model.UserProfile{UserID: "u1"}

		rec := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"})

		assert.Empty(t, rec.Header().Values("X-Robots-Tag"))
		assert.Equal(t, "public, max-age=15", rec.Header().Get("Cache-Control"))
	})

	t.Run("reversi と announcement は 1 時間", func(t *testing.T) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		userRepo.Users["u2"] = ssrTestUser("u2", "bob")
		h.reversiRepo = &reversiSSRRepo{games: map[string]*model.ReversiGame{
			"g1": {ID: "g1", User1ID: "u1", User2ID: "u2"},
		}}
		annRepo := testutil.NewMockAnnouncementRepository()
		annRepo.Items["a1"] = &model.Announcement{ID: "a1", Title: "お知らせ", Text: "本文"}
		h.announceRepo = annRepo

		game := ssrGet(t, h.ReversiGamePage, "/reversi/g/g1", map[string]string{"game": "g1"})
		assert.Equal(t, "public, max-age=3600", game.Header().Get("Cache-Control"))

		ann := ssrGet(t, h.AnnouncementPage, "/announcements/a1", map[string]string{"id": "a1"})
		assert.Equal(t, "public, max-age=3600", ann.Header().Get("Cache-Control"))
	})

	// private の Page は、作者以外に題名・要約・ID を出さない (#3479)。HTML は
	// 閲覧者を区別しないので、Page が無いときと同じ応答にする。Cache-Control が
	// 違うだけでも存在が分かるので、ヘッダーと本文の両方を比べる。
	t.Run("private の page は無い page と同じ応答", func(t *testing.T) {
		get := func(t *testing.T, name string, visibility model.PageVisibility) *httptest.ResponseRecorder {
			t.Helper()
			h, userRepo, _ := newSSRTestHandler(t)
			userRepo.Users["u1"] = ssrTestUser("u1", "alice")
			pageRepo := testutil.NewMockPageRepository()
			summary := "SECRET-SUMMARY"
			pageRepo.Pages["p1"] = &model.Page{
				ID: "secretpageid", UserID: "u1", Name: "about", Title: "SECRET-TITLE",
				Summary: &summary, Visibility: visibility,
			}
			h.pageRepo = pageRepo
			return ssrGet(t, h.UserPagePage, "/@alice/pages/"+name,
				map[string]string{"acct": "alice", "page": name})
		}

		public := get(t, "about", model.PageVisibilityPublic)
		assert.Equal(t, "public, max-age=15", public.Header().Get("Cache-Control"))
		assert.Contains(t, public.Body.String(), "SECRET-TITLE")

		private := get(t, "about", model.PageVisibilityPrivate)
		missing := get(t, "nothing", model.PageVisibilityPrivate)
		assert.Equal(t, missing.Code, private.Code)
		assert.Equal(t, missing.Header().Get("Cache-Control"), private.Header().Get("Cache-Control"))
		for _, secret := range []string{"SECRET-TITLE", "SECRET-SUMMARY", "secretpageid"} {
			assert.NotContains(t, private.Body.String(), secret)
		}
	})

	// 対象が見つからないページは shell の既定値。
	t.Run("素の shell は 30 秒", func(t *testing.T) {
		h, _, _ := newSSRTestHandler(t)

		rec := ssrGet(t, h.NotePage, "/notes/ghost", map[string]string{"id": "ghost"})

		assert.Equal(t, "public, max-age=30", rec.Header().Get("Cache-Control"))
	})
}

// リモート由来の permalink は、**中身を出さない分岐でも noindex を残す** (#3030)。
// 自インスタンスの URL でリモートのプロフィールやノートが検索結果に出るのを
// 止める。`userHead` は元からその意図で noindex を出していたが、`renderPlain` へ
// 落ちる分岐では `userHead` ごと消えていた。**`ugcVisibilityForVisitor` の DB
// 既定は 'local'** なので、**既定の構成ではリモートの permalink が 1 つも
// noindex になっていなかった**。
func TestSSRRemoteContentStaysNoindexWhenHidden(t *testing.T) {
	const noindex = `<meta name="robots" content="noindex">`
	host := "remote.example"

	setup := func(t *testing.T, ugc string) (*ssrMetaHandler, *testutil.MockUserRepository, *testutil.MockNoteRepository) {
		t.Helper()
		h, userRepo, noteRepo := newSSRTestHandler(t)
		metaRepo := testutil.NewMockMetaRepository()
		metaRepo.Meta = &model.Meta{ID: "x", UgcVisibilityForVisitor: ugc}
		h.metaRepo = metaRepo

		alice := ssrTestUser("u1", "alice")
		userRepo.Users["u1"] = alice
		bob := ssrTestUser("u2", "bob")
		bob.Host = &host
		userRepo.Users["u2"] = bob

		localText, remoteText := "local note", "remote note"
		noteRepo.Notes["n1"] = &model.Note{
			ID: "n1", UserID: "u1", User: alice, Text: &localText,
			Visibility: model.NoteVisibilityPublic,
		}
		noteRepo.Notes["n2"] = &model.Note{
			ID: "n2", UserID: "u2", User: bob, Text: &remoteText, UserHost: &host,
			Visibility: model.NoteVisibilityPublic,
		}
		return h, userRepo, noteRepo
	}

	// 見せる / 見せないの設定に関わらずリモートは noindex。'all' は本文も出す
	// 経路なので userHead 側、それ以外は bail-out 側が出す。
	for _, ugc := range []string{"", "local", "all", "none"} {
		t.Run("remote user ugc="+ugc, func(t *testing.T) {
			h, _, _ := setup(t, ugc)
			got := ssrGet(t, h.UserPage, "/@bob@remote.example",
				map[string]string{"acct": "bob@remote.example"}).Body.String()
			assert.Contains(t, got, noindex, "リモートのプロフィールが検索対象のまま")
		})
		t.Run("remote note ugc="+ugc, func(t *testing.T) {
			h, _, _ := setup(t, ugc)
			got := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
			assert.Contains(t, got, noindex, "リモートのノートが検索対象のまま")
		})
	}

	// **ローカルまで noindex にしない。** 未ログインに見せない構成 (`none`) で
	// ローカルを外すのは upstream 同様 robots.txt の役目で、ここで広げると
	// 自鯖のページが検索から消える。
	t.Run("local は none でも noindex にしない", func(t *testing.T) {
		h, _, _ := setup(t, "none")
		user := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()
		assert.NotContains(t, user, noindex, "ローカルのプロフィールまで検索から外している")
		note := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()
		assert.NotContains(t, note, noindex, "ローカルのノートまで検索から外している")
	})

	// 中身を出さない分岐は visitor gate だけではない。**どれもリモートなら
	// noindex を残す**。
	t.Run("凍結したリモートユーザー", func(t *testing.T) {
		h, userRepo, _ := setup(t, "all")
		u := userRepo.Users["u2"]
		u.IsSuspended = true
		got := ssrGet(t, h.UserPage, "/@bob@remote.example",
			map[string]string{"acct": "bob@remote.example"}).Body.String()
		assert.NotContains(t, got, "misskey:user-id", "凍結ユーザーの meta を出している")
		assert.Contains(t, got, noindex, "凍結したリモートユーザーが検索対象のまま")
	})

	t.Run("非公開のリモートノート", func(t *testing.T) {
		h, _, noteRepo := setup(t, "all")
		noteRepo.Notes["n2"].Visibility = model.NoteVisibilityFollowers
		got := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
		assert.NotContains(t, got, "misskey:note-id", "非公開ノートの meta を出している")
		assert.Contains(t, got, noindex, "非公開のリモートノートが検索対象のまま")
	})

	t.Run("ログイン必須のリモートユーザーのノート", func(t *testing.T) {
		h, userRepo, _ := setup(t, "all")
		userRepo.Users["u2"].RequireSigninToViewContents = true
		got := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
		assert.NotContains(t, got, "misskey:note-id", "ログイン必須ノートの meta を出している")
		assert.Contains(t, got, noindex, "ログイン必須のリモートノートが検索対象のまま")
	})

	t.Run("リモートユーザーの Pages", func(t *testing.T) {
		h, _, _ := setup(t, "local")
		got := ssrGet(t, h.UserPagePage, "/@bob@remote.example/pages/x",
			map[string]string{"acct": "bob@remote.example", "page": "x"}).Body.String()
		assert.Contains(t, got, noindex, "リモートの Pages が検索対象のまま")
	})

	// **まだ解決していないリモートユーザーも noindex。** acct 文字列だけで
	// 「よそのインスタンスの誰か」と分かる。`ugcVisibilityForVisitor` が `all` の
	// 構成では SPA が初回アクセスでリモートを解決してプロフィールを描くので、
	// ここを素通しにすると**初回のクロールだけ index される**窓ができる。
	t.Run("未知のリモート acct", func(t *testing.T) {
		for _, ugc := range []string{"local", "all"} {
			h, _, _ := setup(t, ugc)
			got := ssrGet(t, h.UserPage, "/@nobody@remote.example",
				map[string]string{"acct": "nobody@remote.example"}).Body.String()
			assert.Containsf(t, got, noindex,
				"未解決のリモートユーザーが検索対象のまま (ugc=%s)", ugc)
			page := ssrGet(t, h.UserPagePage, "/@nobody@remote.example/pages/x",
				map[string]string{"acct": "nobody@remote.example", "page": "x"}).Body.String()
			assert.Containsf(t, page, noindex,
				"未解決のリモートユーザーの Pages が検索対象のまま (ugc=%s)", ugc)
		}
	})

	// **自ホスト宛ての acct と単なる未知のローカル acct は据え置き。** ここまで
	// noindex にすると、タイプミスした URL 経由で自鯖のページが検索から外れる。
	t.Run("未知のローカル acct は据え置き", func(t *testing.T) {
		h, _, _ := setup(t, "local")
		for _, acct := range []string{"nobody", "nobody@example.test"} {
			got := ssrGet(t, h.UserPage, "/@"+acct, map[string]string{"acct": acct}).Body.String()
			assert.NotContainsf(t, got, noindex, "ローカル扱いの acct を noindex にしている (%s)", acct)
		}
	})

	// **リモート判定は 2 つのフィールドを見る。** `note.userHost` は作成時に
	// `user.host` を写した値、`note.User` は Preload 依存でどちらも単独では
	// 欠けうる。片方だけを見ると「中身を出さない分岐」と「完全に描く経路」で
	// 判定が変わる。
	t.Run("片方のフィールドだけでリモートと分かるノート", func(t *testing.T) {
		for _, tt := range []struct {
			name string
			mut  func(n *model.Note)
		}{
			{"User が埋まっていない", func(n *model.Note) { n.User = nil }},
			{"userHost が埋まっていない", func(n *model.Note) { n.UserHost = nil }},
		} {
			t.Run(tt.name+"/完全に描く経路", func(t *testing.T) {
				h, _, noteRepo := setup(t, "all")
				tt.mut(noteRepo.Notes["n2"])
				got := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
				assert.Contains(t, got, noindex, "リモートのノートが検索対象のまま")
			})
			t.Run(tt.name+"/中身を出さない分岐", func(t *testing.T) {
				h, _, noteRepo := setup(t, "all")
				tt.mut(noteRepo.Notes["n2"])
				noteRepo.Notes["n2"].Visibility = model.NoteVisibilityFollowers
				got := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()
				assert.NotContains(t, got, "misskey:note-id", "非公開ノートの meta を出している")
				assert.Contains(t, got, noindex, "リモートのノートが検索対象のまま")
			})
		}
	})
}

// ssrDeliveryRegistry returns a registry whose plugin restricts the notes in
// targets, or fails every lookup when fail is set.
func ssrDeliveryRegistry(t *testing.T, targets map[string]plugin.DeliveryTargets, fail bool, asked *[]string) *notedelivery.Registry {
	t.Helper()
	r := notedelivery.New()
	require.NoError(t, r.Add("targets", plugin.NoteDeliveryRegistration{
		Prepare: func(context.Context, plugin.NoteDeliveryPrepareRequest) error { return nil },
		Targets: func(_ context.Context, ids []string) (map[string]plugin.DeliveryTargets, error) {
			if asked != nil {
				*asked = append(*asked, ids...)
			}
			if fail {
				return nil, errors.New("plugin down")
			}
			return targets, nil
		},
	}))
	return r
}

// A note a plugin restricts gets no meta: an excluded server building a link
// card from /notes/:id would otherwise read its summary without signing or
// naming itself (#4199).
func TestSSRNotePage_DeliveryRestrictedNoteHasNoMeta(t *testing.T) {
	for name, tc := range map[string]struct {
		targets  map[string]plugin.DeliveryTargets
		fail     bool
		wantMeta bool
	}{
		"exclude":           {targets: map[string]plugin.DeliveryTargets{"n1": {Mode: plugin.DeliveryTargetsExclude, Hosts: []string{"bad.example"}}}},
		"include":           {targets: map[string]plugin.DeliveryTargets{"n1": {Mode: plugin.DeliveryTargetsInclude, Hosts: []string{"a.example"}}}},
		"plugin failure":    {fail: true},
		"not restricted":    {targets: map[string]plugin.DeliveryTargets{}, wantMeta: true},
		"other note listed": {targets: map[string]plugin.DeliveryTargets{"n2": {Mode: plugin.DeliveryTargetsInclude}}, wantMeta: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, userRepo, noteRepo := newSSRTestHandler(t)
			h.noteDelivery = ssrDeliveryRegistry(t, tc.targets, tc.fail, nil)
			alice := ssrTestUser("u1", "alice")
			userRepo.Users["u1"] = alice
			text := "narrowed"
			noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "u1", User: alice, Text: &text, Visibility: model.NoteVisibilityPublic}

			body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

			if tc.wantMeta {
				assert.Contains(t, body, `<meta name="misskey:note-id" content="n1">`)
				assert.Contains(t, body, "narrowed")
				return
			}
			assert.NotContains(t, body, "misskey:note-id")
			assert.NotContains(t, body, "narrowed")
		})
	}
}

// Remote notes are never narrowed by the plugins, so they are not asked about.
func TestSSRNotePage_RemoteNoteDoesNotAskThePlugins(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	// リモートの投稿も meta を出す構成にして、判定の手前で止まらないようにする。
	h.metaRepo.(*testutil.MockMetaRepository).Meta.UgcVisibilityForVisitor = "all"
	var asked []string
	h.noteDelivery = ssrDeliveryRegistry(t, map[string]plugin.DeliveryTargets{}, false, &asked)
	host := "remote.example"
	bob := ssrTestUser("u2", "bob")
	bob.Host = &host
	userRepo.Users["u2"] = bob
	text := "remote"
	noteRepo.Notes["n2"] = &model.Note{ID: "n2", UserID: "u2", User: bob, UserHost: &host, Text: &text, Visibility: model.NoteVisibilityPublic}

	body := ssrGet(t, h.NotePage, "/notes/n2", map[string]string{"id": "n2"}).Body.String()

	assert.Contains(t, body, `<meta name="misskey:note-id" content="n2">`)
	assert.Empty(t, asked)
}

// The user page of a local user who deleted their account carries no meta,
// even without the suspension flag (#4385).
func TestSSRUserPage_DeletedLocalUserHasNoMeta(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	alice.IsDeleted = true
	userRepo.Users["u1"] = alice

	body := ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"}).Body.String()

	assert.NotContains(t, body, "misskey:user-id")
}

// The note page of a note kept after its local author deleted their account
// carries no meta, so crawlers and link previews get nothing (#4385).
func TestSSRNotePage_DeletedLocalAuthorHasNoMeta(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	alice.IsDeleted = true
	userRepo.Users["u1"] = alice
	text := "retained"
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "u1", User: alice, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	}

	body := ssrGet(t, h.NotePage, "/notes/n1", map[string]string{"id": "n1"}).Body.String()

	assert.NotContains(t, body, "misskey:note-id")
	assert.NotContains(t, body, "retained")
}

// The quote or reply summary of an active user's note does not carry the text
// of a note kept after its local author deleted their account (#4385).
func TestSSRNotePage_SummaryHidesDeletedLocalAuthor(t *testing.T) {
	h, userRepo, noteRepo := newSSRTestHandler(t)
	alice := ssrTestUser("u1", "alice")
	userRepo.Users["u1"] = alice
	gone := ssrTestUser("u2", "gone")
	gone.IsDeleted = true
	userRepo.Users["u2"] = gone
	kept := "retained body"
	noteRepo.Notes["kept"] = &model.Note{ID: "kept", UserID: "u2", User: gone, Text: &kept, Visibility: model.NoteVisibilityPublic}
	keptID := "kept"
	quoting, replying := "quoting", "replying"
	noteRepo.Notes["q1"] = &model.Note{ID: "q1", UserID: "u1", User: alice, Text: &quoting, RenoteID: &keptID, Visibility: model.NoteVisibilityPublic}
	noteRepo.Notes["r1"] = &model.Note{ID: "r1", UserID: "u1", User: alice, Text: &replying, ReplyID: &keptID, Visibility: model.NoteVisibilityPublic}

	quote := ssrGet(t, h.NotePage, "/notes/q1", map[string]string{"id": "q1"}).Body.String()
	assert.Contains(t, quote, "misskey:note-id", "the active user's note keeps its meta")
	assert.NotContains(t, quote, kept)
	assert.Contains(t, quote, "RN: (⛔)")

	reply := ssrGet(t, h.NotePage, "/notes/r1", map[string]string{"id": "r1"}).Body.String()
	assert.NotContains(t, reply, kept)
	assert.Contains(t, reply, "RE: (⛔)")
}

// The page of a gallery post kept after its local author deleted their account
// carries no title, description, image or author (#4385).
func TestSSRGalleryPage_DeletedLocalAuthorHasNoMeta(t *testing.T) {
	h, userRepo, _ := newSSRTestHandler(t)
	gone := ssrTestUser("u1", "gone")
	gone.IsDeleted = true
	userRepo.Users["u1"] = gone
	galleryRepo := testutil.NewMockGalleryRepository()
	desc := "retained description"
	galleryRepo.Posts["p1"] = &model.GalleryPost{ID: "p1", UserID: "u1", Title: "retained title", Description: &desc, FileIDs: []string{}}
	h.galleryRepo = galleryRepo

	body := ssrGet(t, h.GalleryPage, "/gallery/p1", map[string]string{"post": "p1"}).Body.String()
	assert.NotContains(t, body, "retained title")
	assert.NotContains(t, body, desc)
	assert.NotContains(t, body, "misskey:gallery-post-id")
}

// While the profile cannot be read, a page keeps the robots directives its
// owner may have asked for (#4581).
func TestSSRPages_ProfileFailureKeepsRobotsDirectives(t *testing.T) {
	const (
		noindex   = `<meta name="robots" content="noindex">`
		noimageai = `<meta name="robots" content="noimageai">`
		noai      = `<meta name="robots" content="noai">`
	)
	userPage := func(h *ssrMetaHandler) *httptest.ResponseRecorder {
		return ssrGet(t, h.UserPage, "/@alice", map[string]string{"acct": "alice"})
	}
	clipPage := func(h *ssrMetaHandler) *httptest.ResponseRecorder {
		return ssrGet(t, h.ClipPage, "/clips/c1", map[string]string{"clip": "c1"})
	}
	newHandler := func() (*ssrMetaHandler, *testutil.MockUserRepository) {
		h, userRepo, _ := newSSRTestHandler(t)
		userRepo.Users["u1"] = ssrTestUser("u1", "alice")
		clipRepo := testutil.NewMockClipRepository()
		clipRepo.Clips["c1"] = &model.Clip{ID: "c1", UserID: "u1", Name: "clip", IsPublic: true}
		h.clipRepo = clipRepo
		return h, userRepo
	}
	assertDirectives := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		body := rec.Body.String()
		assert.Equal(t, 1, strings.Count(body, noindex))
		assert.Contains(t, body, noimageai)
		assert.Contains(t, body, noai)
		assert.Equal(t, []string{"noimageai", "noai"}, rec.Header().Values("X-Robots-Tag"))
	}

	t.Run("profile read fails", func(t *testing.T) {
		h, userRepo := newHandler()
		userRepo.FindProfileErr = errors.New("db down")
		rec := userPage(h)
		assertDirectives(t, rec)
		// 読めなかったものを、空の紹介文として出さない。
		assert.NotContains(t, rec.Body.String(), `property="og:description"`)
		assertDirectives(t, clipPage(h))
	})
	t.Run("the author's row is missing too", func(t *testing.T) {
		h, userRepo := newHandler()
		userRepo.FindProfileErr = errors.New("db down")
		delete(userRepo.Users, "u1")
		rec := clipPage(h)
		assertDirectives(t, rec)
		assert.NotContains(t, rec.Body.String(), "misskey:user-id")
	})
	t.Run("a missing profile adds nothing", func(t *testing.T) {
		h, _ := newHandler()
		rec := userPage(h)
		assert.NotContains(t, rec.Body.String(), `name="robots"`)
		assert.Empty(t, rec.Header().Values("X-Robots-Tag"))
	})
}

// failingSSRRepos fail every read with err. 使う読み取りだけを持ち、ほかは埋め込みで
// 型を満たす。
type (
	failingNoteSSRRepo struct {
		*testutil.MockNoteRepository
		err error
	}
	failingPageSSRRepo struct {
		repository.PageRepository
		err error
	}
	failingClipSSRRepo struct {
		repository.ClipRepository
		err error
	}
	failingFlashSSRRepo struct {
		repository.FlashRepository
		err error
	}
	failingChannelSSRRepo struct {
		repository.ChannelRepository
		err error
	}
	failingReversiSSRRepo struct {
		repository.ReversiRepository
		err error
	}
	failingAnnouncementSSRRepo struct {
		repository.AnnouncementRepository
		err error
	}
)

func (r failingNoteSSRRepo) FindByIDWithUserOnPrimary(string) (*model.Note, error) {
	return nil, r.err
}
func (r failingPageSSRRepo) FindByUserAndName(string, string) (*model.Page, error) {
	return nil, r.err
}
func (r failingClipSSRRepo) FindByID(string) (*model.Clip, error)       { return nil, r.err }
func (r failingFlashSSRRepo) FindByID(string) (*model.Flash, error)     { return nil, r.err }
func (r failingChannelSSRRepo) FindByID(string) (*model.Channel, error) { return nil, r.err }
func (r failingReversiSSRRepo) FindByID(string) (*model.ReversiGame, error) {
	return nil, r.err
}
func (r failingAnnouncementSSRRepo) FindByID(string) (*model.Announcement, error) {
	return nil, r.err
}

// A page whose row cannot be read is served without its content, with noindex
// and no-store. A missing row keeps the plain shell (#4581).
func TestSSRPages_ReadFailureIsNotIndexedNorKept(t *testing.T) {
	const noindex = `<meta name="robots" content="noindex">`
	get := func(page func(*ssrMetaHandler) echo.HandlerFunc, params map[string]string) func(*testing.T, *ssrMetaHandler) *httptest.ResponseRecorder {
		return func(t *testing.T, h *ssrMetaHandler) *httptest.ResponseRecorder {
			return ssrGet(t, page(h), "/", params)
		}
	}
	userPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.UserPage }, map[string]string{"acct": "alice"})
	pagePage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.UserPagePage }, map[string]string{"acct": "alice", "page": "p"})
	notePage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.NotePage }, map[string]string{"id": "x"})
	clipPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.ClipPage }, map[string]string{"clip": "x"})
	flashPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.FlashPage }, map[string]string{"id": "x"})
	galleryPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.GalleryPage }, map[string]string{"post": "x"})
	channelPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.ChannelPage }, map[string]string{"channel": "x"})
	reversiPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.ReversiGamePage }, map[string]string{"game": "x"})
	announcementPage := get(func(h *ssrMetaHandler) echo.HandlerFunc { return h.AnnouncementPage }, map[string]string{"id": "x"})

	failUser := func(_ *ssrMetaHandler, users *testutil.MockUserRepository, err error) {
		users.FindByUsernameLowerFn = func(string, *string) (*model.User, error) { return nil, err }
	}
	tests := []struct {
		name string
		page func(*testing.T, *ssrMetaHandler) *httptest.ResponseRecorder
		// setUp は、読み取りの 1 つが err を返すようにする。
		setUp func(h *ssrMetaHandler, users *testutil.MockUserRepository, err error)
		// contentWithoutRow は、その行が無くても中身を出すページ (作者や対局者の行)。
		contentWithoutRow bool
	}{
		{name: "user", page: userPage, setUp: failUser},
		{name: "user of a page", page: pagePage, setUp: failUser},
		{name: "page", page: pagePage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.pageRepo = failingPageSSRRepo{err: err}
		}},
		{name: "note", page: notePage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.noteRepo = failingNoteSSRRepo{err: err}
		}},
		{name: "clip", page: clipPage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.clipRepo = failingClipSSRRepo{err: err}
		}},
		{name: "clip author", page: clipPage, contentWithoutRow: true, setUp: func(h *ssrMetaHandler, users *testutil.MockUserRepository, err error) {
			clips := testutil.NewMockClipRepository()
			clips.Clips["x"] = &model.Clip{ID: "x", UserID: "u1", Name: "secret title", IsPublic: true}
			h.clipRepo = clips
			users.FindErr = err
		}},
		{name: "flash", page: flashPage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.flashRepo = failingFlashSSRRepo{err: err}
		}},
		{name: "flash author", page: flashPage, contentWithoutRow: true, setUp: func(h *ssrMetaHandler, users *testutil.MockUserRepository, err error) {
			flashes := testutil.NewMockFlashRepository()
			flashes.Flashes["x"] = &model.Flash{ID: "x", UserID: "u1", Title: "secret title", Visibility: "public"}
			h.flashRepo = flashes
			users.FindErr = err
		}},
		{name: "gallery post", page: galleryPage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			posts := testutil.NewMockGalleryRepository()
			posts.Err = err
			h.galleryRepo = posts
		}},
		{name: "gallery author", page: galleryPage, contentWithoutRow: true, setUp: func(h *ssrMetaHandler, users *testutil.MockUserRepository, err error) {
			posts := testutil.NewMockGalleryRepository()
			posts.Posts["x"] = &model.GalleryPost{ID: "x", UserID: "u1", Title: "secret title"}
			h.galleryRepo = posts
			users.FindErr = err
		}},
		{name: "channel", page: channelPage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.channelRepo = failingChannelSSRRepo{err: err}
		}},
		{name: "reversi game", page: reversiPage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.reversiRepo = failingReversiSSRRepo{err: err}
		}},
		{name: "reversi player", page: reversiPage, contentWithoutRow: true, setUp: func(h *ssrMetaHandler, users *testutil.MockUserRepository, err error) {
			h.reversiRepo = &reversiSSRRepo{games: map[string]*model.ReversiGame{
				"x": {ID: "x", User1ID: "u1", User2ID: "u2", User2: ssrTestUser("u2", "secret title")},
			}}
			users.FindErr = err
		}},
		{name: "announcement", page: announcementPage, setUp: func(h *ssrMetaHandler, _ *testutil.MockUserRepository, err error) {
			h.announceRepo = failingAnnouncementSSRRepo{err: err}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serve := func(err error) *httptest.ResponseRecorder {
				h, users, _ := newSSRTestHandler(t)
				users.Users["u1"] = ssrTestUser("u1", "alice")
				tt.setUp(h, users, err)
				rec := tt.page(t, h)
				require.Equal(t, http.StatusOK, rec.Code)
				return rec
			}

			failed := serve(errors.New("db down"))
			assert.Equal(t, "no-store", failed.Header().Get("Cache-Control"))
			assert.Equal(t, 1, strings.Count(failed.Body.String(), noindex))
			assert.NotContains(t, failed.Body.String(), "secret title")
			assert.NotContains(t, failed.Body.String(), "misskey:user-id")

			missing := serve(repository.ErrNotFound)
			assert.Contains(t, missing.Header().Get("Cache-Control"), "public, max-age=")
			assert.NotContains(t, missing.Body.String(), noindex)
			assert.Equal(t, tt.contentWithoutRow, strings.Contains(missing.Body.String(), "secret title"))
		})
	}
}
