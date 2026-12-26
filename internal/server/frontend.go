package server

import (
	"encoding/json"
	"fmt"
	stdhtml "html"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/api/meta"
	"github.com/elythia-network/elythia/internal/api/oauth"
	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/core/signup"
	coretranslate "github.com/elythia-network/elythia/internal/core/translate"
	"github.com/elythia-network/elythia/internal/frontendutil"
	"github.com/elythia-network/elythia/internal/misc/htmltext"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
	"gorm.io/datatypes"
)

// defaultInstanceDescription mirrors upstream `views/_.ts` の defaultDescription.
// meta.description が空のときの og:description / description に使う。
const defaultInstanceDescription = "✨🌎✨ A interplanetary communication platform ✨🚀✨"

// sameOriginURL reports whether u is served from the instance's own origin.
//
// 相対パスと自 origin の絶対 URL だけを true にする。`//other.example/x` は
// scheme-relative で別 origin なので、`/` 始まりの判定より先に弾く。
func sameOriginURL(base, u string) bool {
	if strings.HasPrefix(u, "//") {
		return false
	}
	if strings.HasPrefix(u, "/") {
		return true
	}
	base = strings.TrimSuffix(base, "/")
	return u == base || strings.HasPrefix(u, base+"/")
}

// frontendHTML generates the HTML shell for the Misskey frontend. When a
// built asset bundle is present the HTML wires CLIENT_ENTRY for production
// mode; otherwise it falls back to the Vite dev-server path.
// proxyAccountResolver is used to populate the embedded meta JSON's
// proxyAccountName field; passing nil leaves the value as null (appropriate
// for pre-setup instances).
// adRepo supplies the embedded meta's active ads; passing nil leaves them empty.
func frontendHTML(cfg *config.Config, metaRepo repository.MetaRepository, proxyAccountResolver meta.ProxyAccountResolver, chunkedUpload meta.ChunkedUploadCapability, setup *meta.SetupDetector, adRepo repository.AdRepository, noteDeliveryPlugins meta.NoteDeliveryPlugins, browser pluginBrowserPolicy) echo.HandlerFunc {
	// ビルド済みアセットからCLIENT_ENTRYを取得 (dev モードでは常に dev server を見る)
	clientEntry := clientEntryFor(cfg)
	loader := loaderAssetsFor(cfg)

	return func(c *echo.Context) error {
		return renderFrontendShell(c, cfg, metaRepo, proxyAccountResolver, chunkedUpload, setup, adRepo, noteDeliveryPlugins, clientEntry, loader, shellOverrides{}, browser)
	}
}

// shellOverrides carries the per-page values that upstream passes to base.tsx
// as props. permalink (note / user 等) はこれでインスタンス既定を差し替える。
//
// ゼロ値は「差し替え無し」= 従来の shell。
type shellOverrides struct {
	// Head is injected verbatim into <head> (upstream の metaSlot 相当)。
	// OAuth 同意画面の misskey:oauth:* もここを使う (#1899)。
	Head string
	// Title replaces the <title> text. 空ならインスタンス名。
	Title string
	// Description replaces <meta name="description"> / og:description.
	// nil は「差し替え無し」でインスタンスの description を使う。空文字は
	// upstream と同じく defaultDescription に落ちる (タグ自体は出る)。
	Description *string
	// OG is the OGP block (upstream の ogSlot 相当)。非空なら shell 側の
	// 既定 OGP を出さない。両方出すと og:title が 2 つ並び、パーサは先頭を
	// 採用するのでページ固有の値が無視される (#2527)。
	OG string
	// NoIndex emits `<meta name="robots" content="noindex">` (upstream base.tsx
	// の `props.noindex`)。検索結果に出す意味が無いページ (タグ一覧など) 用で、
	// ユーザーの noCrawle 由来のものは Head 側に入る。
	NoIndex bool
	// CacheControl overrides the shell の既定値 (`public, max-age=30`)。
	// upstream はページ種別ごとに違う値を出す (permalink 15s、reversi や
	// announcement は 3600s)。
	CacheControl string
	// RobotsTag emits `X-Robots-Tag` ヘッダー。upstream は preventAiLearning の
	// ユーザーのページで noimageai / noai を出す。HTML を解析しないクローラにも
	// 効くのが meta 版との違い。
	RobotsTag []string
	// ClientCtx is the HTML-safe JSON of misskey_clientCtx (#4271)。空なら要素を
	// 出さない。中身は ssr_meta.go が未ログインの API と同じ関数で組む。
	ClientCtx string
}

// clientPreloadsJS returns the JS array literal of the chunks the boot loader
// should modulepreload before it imports the entry.
//
// 起動の読み込みは entry → 静的 import の深さ 1 → 2 → 3 と直列に進む。boot.js が
// 一覧を先に modulepreload で並べると、取得が 1 往復にまとまる (#3613)。パスの
// `scripts` はロケールに置き換わるので、ここでは一覧だけを渡し、boot.js が lang を
// 当てはめる。dev モード (entry 無し) では空にする。
func clientPreloadsJS(entry frontendutil.ClientEntryInfo) string {
	if entry.Script == "" || len(entry.Preloads) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(entry.Preloads)
	return escapeJSONForScript(string(b))
}

// defaultShellCacheControl mirrors upstream の renderBase (`public, max-age=30`)。
const defaultShellCacheControl = "public, max-age=30"

// defaultThemeColor is the browser UI color used when the server has no
// theme color configured.
//
// upstream の既定は #86b300 (Misskey の緑)。起動画面の夜空の上でステータスバーや
// アドレスバーだけが緑になるので、夜空と同じ色にした。`/api/meta` の
// themeColor は null のまま返し、nodeinfo の既定も upstream のまま据え置く
// (どちらも他のクライアントやサーバーが読む値なので、意味を変えない)。
const defaultThemeColor = "#0a112e"

// splashMarkup is the night-sky startup screen shown while the client boots.
//
// 背景・星雲・アイコンは `packages/frontend/public/loader/style.css` が描き、
// 星と流れ星は `loader/boot.js` が #splashSky に描く。スクリプトが動かない
// 環境でも、夜空とアイコンだけは出る。
//
// **スピナーは置かない。** 以前の 6 点のスピナー (#2549) はやめ、画面全体を
// 夜空にして待ち時間そのものを見せる形にした (2.0.0)。
//
// **色はテーマカラーから取らない。** 夜空の配色は既定アイコンから決めた
// 固定の色で、管理者のテーマカラーを入れると夜空の上で浮く。
// `%s` にはアイコンの URL (HTML escape 済み) が入る。
const splashMarkup = `<div id="splash">
<div class="splashNebula n1"></div><div class="splashNebula n2"></div><div class="splashNebula n3"></div>
<canvas id="splashSky"></canvas>
<div id="splashMark"><img id="splashIcon" src="%s" alt="" /></div>
</div>`

// renderFrontendShell renders the Misskey frontend SPA shell.
//
// clientEntry and loader are read at construction (clientEntryFor /
// loaderAssetsFor) and passed in, so each generation renders the frontend it
// was built with.
func renderFrontendShell(c *echo.Context, cfg *config.Config, metaRepo repository.MetaRepository, proxyAccountResolver meta.ProxyAccountResolver, chunkedUpload meta.ChunkedUploadCapability, setup *meta.SetupDetector, adRepo repository.AdRepository, noteDeliveryPlugins meta.NoteDeliveryPlugins, clientEntry frontendutil.ClientEntryInfo, loader frontendutil.LoaderAssets, ov shellOverrides, browser pluginBrowserPolicy) error {
	instanceName := config.DisplayName
	// og:description の既定値は upstream views/_.ts の defaultDescription。
	// `<meta name="description">` の方は upstream と同じく meta.description が
	// null のときは**タグごと出さない**ので、有無を別に持つ。
	instanceDesc := defaultInstanceDescription
	hasInstanceDesc := false
	// og:image は upstream (ClientServerService.ts:441) と同じく banner を使う。
	// 未設定ならタグごと省略する。以前は icon を入れていたが、既定値が
	// `/static-assets/icons/192.png` という相対 URL で OGP としては解決できず、
	// そもそも upstream と別の画像になっていた。
	bannerURL := ""
	// `<link rel="icon">` と `<link rel="apple-touch-icon">` は upstream
	// base.tsx と同じ fallback を持つ (前者は /favicon.ico、後者は
	// /apple-touch-icon.png)。og:image とは別 field なので変数を分ける。
	faviconURL := "/favicon.ico"
	// iOS Safari は明示された apple-touch-icon を manifest の icons より
	// 優先する。この link が無いと manifest 側にフォールバックし、
	// purpose:maskable の 192/512 が候補から外れて splash.png が
	// ホーム画面アイコンに選ばれてしまう (#2527)。管理者が設定したアイコンを
	// 使う経路でも同じことが起きる。
	appleTouchIconURL := "/apple-touch-icon.png"
	themeColor := defaultThemeColor
	// splash 中央のアイコンは upstream `_splash.tsx` 互換で server
	// iconUrl を使う (= 管理者が設定したインスタンス画像)。未設定なら
	// `/static-assets/splash.png` (既定の Elythia のアイコン) にフォールバック。
	// mascotImageUrl (Ai キャラ) は別 field で splash には使わない (#993)。
	splashIconURL := "/static-assets/splash.png"
	// metaJSON は meta を取れなかったとき空のままにし、misskey_meta の要素を出さない。
	// 空の object を埋めると、frontend は新しいものとして localStorage の
	// インスタンス情報に上書きし、1 時間は /api/meta を取り直さない (#4581)。
	// 要素が無ければ、手元の情報を使うか /api/meta を取りに行く。
	metaJSON := ""
	prefetchTags := ""
	// CSP に足す設定依存の origin (#2425 / #2501 / #2502)。drive のファイルは
	// object storage から直接配信されるので、`'self'` だけだと enforce 時に
	// 画像・動画・音声が丸ごと表示できなくなる。
	var cspExtra cspExtras
	// **meta を取れたかどうかを外に持ち出す。** CSP の media origin は
	// object storage (meta 依存) と外部 media proxy (cfg のみで決まる) の
	// 両方から来るので、meta の取得に失敗しても後者は足す必要がある。
	var cspMeta *model.Meta
	if m, err := metaRepo.Fetch(); err != nil {
		slog.Error("frontend shell: meta fetch failed", "err", err)
	} else if m != nil {
		cspMeta = m
		if m.Name != nil && *m.Name != "" {
			instanceName = *m.Name
		}
		// upstream base.tsx は `props.desc != null` でタグの有無を、
		// `props.desc || defaultDescription` で中身を決める。空文字は
		// 「タグは出すが既定文言」という扱いになる。
		if m.Description != nil {
			hasInstanceDesc = true
			// サーバーの紹介は HTML を書けるので、平文にしてから入れる (本家 2026.10.1、
			// upstream #18013)。平文にして空になったら、空文字と同じく既定の文言にする。
			if desc := htmltext.PlainText(*m.Description); desc != "" {
				instanceDesc = desc
			}
		}
		if m.BannerURL != nil && *m.BannerURL != "" {
			bannerURL = *m.BannerURL
		}
		if m.IconURL != nil && *m.IconURL != "" {
			splashIconURL = *m.IconURL
			faviconURL = *m.IconURL
		}
		// upstream HtmlTemplateService は appleTouchIcon に app512IconUrl を渡す。
		if m.App512IconURL != nil && *m.App512IconURL != "" {
			appleTouchIconURL = *m.App512IconURL
		}
		if m.ThemeColor != nil && *m.ThemeColor != "" {
			themeColor = *m.ThemeColor
		}
		// upstream base.tsx:52-54 の branding 画像 prefetch。upstream は meta 未設定時に
		// 外部の既定画像 (xn--931a.moe) を入れるが、mk-go は CSP を出すので外部 origin の
		// prefetch は default-src で弾かれ report を汚すだけになる。frontend 側も
		// `v-if="instance.serverErrorImageUrl"` で未設定なら描画しないため、
		// **自 origin に解決できる設定値だけ** prefetch する。
		for _, u := range []*string{m.ServerErrorImageURL, m.InfoImageURL, m.NotFoundImageURL} {
			if u == nil || *u == "" || !sameOriginURL(cfg.URL, *u) {
				continue
			}
			prefetchTags += fmt.Sprintf(`<link rel="prefetch" as="image" href="%s">`, stdhtml.EscapeString(*u)) + "\n"
		}
		metaJSON = buildMetaJSON(cfg, m, proxyAccountResolver, chunkedUpload, setup, adRepo, noteDeliveryPlugins)
		// 有効な captcha 業者の origin (#2502)。無いと enforce で captcha の
		// script が読めずサインアップが壊れる。
		captchaEx := captchaCSPExtras(m.EnableHcaptcha, m.EnableRecaptcha, m.EnableTurnstile)
		cspExtra.Script = captchaEx.Script
		cspExtra.Connect = captchaEx.Connect
		cspExtra.Style = captchaEx.Style
	}
	cspExtra.Media = cspMediaExtras(cfg, cspMeta)
	// 有効なプラグインが宣言した分だけ緩める (#4477)。SPA shell だけで、embed shell
	// には足さない (プラグインの画面は SPA にしか無い)。
	cspExtra.Connect = append(cspExtra.Connect, browser.cspConnect()...)
	cspExtra.Script = append(cspExtra.Script, browser.cspScript()...)
	// **SPA shell にだけ足す。** `/about-misskey` は embed shell には無いので、
	// captcha の origin を embed に足さないのと同じ判断 (使っていない host を
	// CSP に載せない、#2892)。
	cspExtra.Image = creditImageOrigins

	// CLIENT_ENTRYの設定
	clientEntryJS := "null"
	viteClientTag := `<script type="module" src="/vite/@vite/client"></script>`
	cssLinkTags := ""
	if clientEntry.Script != "" {
		clientEntryJS = fmt.Sprintf("'%s'", clientEntry.Script)
		viteClientTag = "" // production ではVite clientは不要
		// Vite manifest の CSS 依存を <link> タグとして挿入する。
		// これがないとエントリの CSS (100KB+) が読み込まれずスタイル崩れになる。
		for _, css := range clientEntry.CSS {
			cssLinkTags += fmt.Sprintf(`<link rel="stylesheet" href="/vite/%s">`, css) + "\n"
		}
		// _boot_.ts が `await import` するアイコンの CSS を先に取りに行かせる (#4266)。
		// entry はこれを読み終えるまで mainBoot() に進まないので、無いと entry の JS →
		// アイコンの CSS → `/api/i` と UI の部品、と 1 往復が直列に入る。`as="style"` の
		// preload は適用されないので、描画は変わらない。
		//
		// **`crossorigin` を付ける。** vite は動的 import の CSS を
		// `<link rel="stylesheet" crossorigin="">` (CORS) で差し込むので、付けないと
		// preload (no-cors) の応答と一致せず、同じ CSS をもう一度取りに行く (embed.go と同じ)。
		for _, css := range clientEntry.PreloadStyles {
			cssLinkTags += fmt.Sprintf(`<link rel="preload" as="style" href="/vite/%s" crossorigin>`, stdhtml.EscapeString(css)) + "\n"
		}
	}

	// permalink (note / user 等) は自前の OGP を持ち込む (ssr_meta.go)。
	// upstream も base.tsx の `ogSlot` をページ側の値ごと差し替える。
	suppressDefaultOG := ov.OG != ""

	// ページ側の description が渡されていればそれを使う。空文字は upstream と
	// 同じく defaultDescription に落ちる (タグ自体は出る)。
	if ov.Description != nil {
		hasInstanceDesc = true
		if *ov.Description != "" {
			instanceDesc = *ov.Description
		} else {
			instanceDesc = defaultInstanceDescription
		}
	} else if suppressDefaultOG {
		// ページ固有の description を持たない permalink では、インスタンスの
		// 説明を出すと「ノートの説明」として誤った内容が読まれる (#2527)。
		hasInstanceDesc = false
	}
	// <title> と opensearch の title だけがページ固有になる。og:site_name /
	// instance_url は upstream でもインスタンスの値のまま。
	pageTitle := instanceName
	if ov.Title != "" {
		pageTitle = ov.Title
	}

	// 条件付きで消えるタグは先に組み立てる。upstream は img / desc が null なら
	// タグ自体を出さないので、空値で属性だけ残すのは互換にならない。
	ogImageTag := ""
	if bannerURL != "" {
		ogImageTag = fmt.Sprintf(`<meta property="og:image" content="%s">`, stdhtml.EscapeString(bannerURL)) + "\n"
	}
	noindexTag := ""
	if ov.NoIndex {
		noindexTag = `<meta name="robots" content="noindex">` + "\n"
	}
	descriptionTag := ""
	if hasInstanceDesc {
		descriptionTag = fmt.Sprintf(`<meta name="description" content="%s">`, stdhtml.EscapeString(instanceDesc)) + "\n"
	}
	// instance 名・description は管理者が自由に入れられる。属性値に生で埋めると
	// `"` や改行で head が壊れる (upstream は kitajs/html が属性を自動 escape する)。
	instanceNameEsc := stdhtml.EscapeString(instanceName)
	pageTitleEsc := stdhtml.EscapeString(pageTitle)
	instanceDescEsc := stdhtml.EscapeString(instanceDesc)
	themeColorEsc := stdhtml.EscapeString(themeColor)
	baseURL := strings.TrimSuffix(cfg.URL, "/")
	baseURLEsc := stdhtml.EscapeString(baseURL)

	// upstream base.tsx の `ogSlot` に相当するブロック。両方出すと 1 ページに
	// og:title が 2 つ並び、**クローラは先頭を採用する**ため、ノートを共有しても
	// 著者名でなくインスタンス名が出ていた。og:site_name / instance_url は upstream
	// でも ogSlot の外なので常に出す。
	ogGroup := ""
	if !suppressDefaultOG {
		ogGroup = `<meta property="og:type" content="website">` + "\n" +
			fmt.Sprintf(`<meta property="og:title" content="%s">`, instanceNameEsc) + "\n" +
			fmt.Sprintf(`<meta property="og:description" content="%s">`, instanceDescEsc) + "\n" +
			ogImageTag +
			fmt.Sprintf(`<meta property="og:url" content="%s">`, baseURLEsc) + "\n" +
			// twitter:card は upstream が `property=` で出しているが、Twitter の
			// 仕様は `name=`。ここは仕様側に合わせたまま維持する。
			`<meta name="twitter:card" content="summary">` + "\n"
	}

	// loader は URL 参照ではなく埋め込む (#2551)。ファイル名にハッシュが付かない
	// ので、参照のままだと内容を変えても URL が変わらず、CDN の手前で古い版が
	// 居座る。HTML だけが新しくなると「新しいマークアップに古い CSS が当たる」
	// 状態になり、スプラッシュが静止したまま表示されなくなる。
	// loader は組み立てのときに読んだもの (#3803)。
	loaderCSSTag := inlineOrLinkCSS(loader.CSS, "/vite/loader/style.css")
	loaderJSTag := inlineOrLinkJS(loader.JS, "/vite/loader/boot.js")

	// **inline script は変数に切り出す。** CSP の hash はこの値から導くので、
	// HTML 側と hash 側で別々に文字列を持つと、片方だけ変えたときに CSP を
	// 有効にしている運用者の画面が真っ白になる (#2786)。
	bootGlobals := fmt.Sprintf(
		`const VERSION = %s; const CLIENT_ENTRY = %s; const CLIENT_PRELOADS = %s; const LANGS = ["ja-JP","en-US"];`,
		jsStringLiteral(cfg.Version), clientEntryJS, clientPreloadsJS(clientEntry))
	// loader は inline のときだけ hash が要る (外部参照なら 'self' で通る)。
	cspExtra.Script = append(cspExtra.Script, cspScriptHashes(bootGlobals, loader.JS)...)

	generatedAt := time.Now().UnixMilli()
	// ページの中身 (#4271)。本家 base.tsx と同じく misskey_meta の後、loader の前に
	// 置く。type="application/json" は実行されないので、CSP の script-src に hash を
	// 足さなくてよい (misskey_meta と同じ)。
	clientCtxTag := ""
	if ov.ClientCtx != "" {
		clientCtxTag = fmt.Sprintf(`<script type="application/json" id="misskey_clientCtx" data-generated-at="%d">%s</script>`, generatedAt, ov.ClientCtx) + "\n"
	}

	metaTagBlock := ""
	if metaJSON != "" {
		metaTagBlock = fmt.Sprintf(`<script type="application/json" id="misskey_meta" data-generated-at="%d">%s</script>`, generatedAt, metaJSON) + "\n"
	}

	html := fmt.Sprintf(`<!DOCTYPE html>
<html><head>
<meta charset="UTF-8">
<meta name="application-name" content="Misskey">
<meta name="referer" content="origin">
<meta property="og:site_name" content="%s">
%s%s<meta name="theme-color" content="%s">
<meta name="theme-color-orig" content="%s">
<meta property="instance_url" content="%s">
<meta name="viewport" content="width=device-width, initial-scale=1, minimum-scale=1, maximum-scale=1, user-scalable=no, viewport-fit=cover">
<meta name="format-detection" content="telephone=no,date=no,address=no,email=no,url=no">
<title>%s</title>
%s<link rel="icon" href="%s">
<link rel="apple-touch-icon" href="%s">
<link rel="manifest" href="/manifest.json">
<link rel="search" type="application/opensearchdescription+xml" title="%s" href="%s/opensearch.xml">
%s%s
%s
%s
%s
<script>%s</script>
%s%s%s
</head><body>
<noscript><p>Please turn on your JavaScript</p></noscript>
%s
</body></html>`,
		instanceNameEsc, ogGroup,
		descriptionTag, themeColorEsc, themeColorEsc, baseURLEsc,
		pageTitleEsc, noindexTag, stdhtml.EscapeString(faviconURL), stdhtml.EscapeString(appleTouchIconURL),
		pageTitleEsc, baseURLEsc,
		prefetchTags, ov.OG+ov.Head, viteClientTag, cssLinkTags,
		loaderCSSTag, bootGlobals,
		metaTagBlock, clientCtxTag, loaderJSTag,
		fmt.Sprintf(splashMarkup, stdhtml.EscapeString(splashIconURL)))

	// **shell を返す経路でだけ CSP を付ける** (#2425)。ここを通るのは catch-all と
	// AP の non-AP fallback の 2 つで、どちらもこの関数を経由するので path 判定が
	// 要らない。API / アセットに誤って付くこともない。
	//
	// `/embed/` は別の shell (`embed.go` の `render`) なので、そちらで同じ policy を
	// 付ける (#2789)。
	applyFrontendCSP(c, cfg.FrontendContentSecurityPolicy, cspExtra)

	cacheControl := ov.CacheControl
	if cacheControl == "" {
		cacheControl = defaultShellCacheControl
	}
	if cspMeta == nil {
		// 名前も CSP の許可も既定のままの HTML を、ブラウザや CDN に持たせない (#4581)。
		cacheControl = "no-store"
	}
	c.Response().Header().Set(echo.HeaderCacheControl, cacheControl)
	for _, v := range ov.RobotsTag {
		c.Response().Header().Add("X-Robots-Tag", v)
	}

	return c.HTML(http.StatusOK, html)
}

// frontendConsentHTML returns an oauth.ConsentRenderer that serves the frontend
// SPA shell with the misskey:oauth:* meta tags injected, so the frontend's
// OAuth component can render the authorization prompt (#1899). Values are
// HTML-escaped (client name/logo are attacker-suppliable via discovery).
func frontendConsentHTML(cfg *config.Config, metaRepo repository.MetaRepository, proxyAccountResolver meta.ProxyAccountResolver, chunkedUpload meta.ChunkedUploadCapability, setup *meta.SetupDetector, adRepo repository.AdRepository, noteDeliveryPlugins meta.NoteDeliveryPlugins, browser pluginBrowserPolicy) oauth.ConsentRenderer {
	clientEntry := clientEntryFor(cfg)
	loader := loaderAssetsFor(cfg)
	return func(c *echo.Context, m oauth.ConsentMeta) error {
		var sb strings.Builder
		sb.WriteString(`<meta name="misskey:oauth:transaction-id" content="` + stdhtml.EscapeString(m.TransactionID) + `">` + "\n")
		sb.WriteString(`<meta name="misskey:oauth:client-name" content="` + stdhtml.EscapeString(m.ClientName) + `">` + "\n")
		if m.ClientLogo != "" {
			sb.WriteString(`<meta name="misskey:oauth:client-logo" content="` + stdhtml.EscapeString(m.ClientLogo) + `">` + "\n")
		}
		sb.WriteString(`<meta name="misskey:oauth:scope" content="` + stdhtml.EscapeString(m.Scope) + `">`)
		// **同意画面は共有キャッシュに載せない。** transaction id を含む HTML が
		// CDN に載ると別の利用者に配られる。upstream も OAuth 側で no-store を
		// 出している (OAuth2ProviderService.ts:322)。
		return renderFrontendShell(c, cfg, metaRepo, proxyAccountResolver, chunkedUpload, setup, adRepo, noteDeliveryPlugins, clientEntry, loader, shellOverrides{
			Head:         sb.String(),
			CacheControl: "no-store",
		}, browser)
	}
}

// buildMetaJSON constructs the /api/meta equivalent JSON for inline embedding.
// adRepo supplies the active ads (`ads`); passing nil leaves the list empty.
// /api/meta ハンドラ (meta/handler.go) の全フィールドを返す。逆向きには一致しない:
// app192IconUrl / app512IconUrl / singleUserMode は /api/meta に無く、こちらにだけある
// (TestSSRMetaCoversAPIMeta が「/api/meta のキーが全部ある」側を固定している)。
// フロントエンドはこのJSONを先に読んで /api/meta の呼び出しを省略する。
func buildMetaJSON(cfg *config.Config, m *model.Meta, proxyAccountResolver meta.ProxyAccountResolver, chunkedUpload meta.ChunkedUploadCapability, setup *meta.SetupDetector, adRepo repository.AdRepository, noteDeliveryPlugins meta.NoteDeliveryPlugins) string {
	// mascotImageUrl フォールバック
	mascot := "/assets/ai.png"
	if m.MascotImageURL != nil && *m.MascotImageURL != "" {
		mascot = *m.MascotImageURL
	}
	// translatorAvailable
	translatorAvailable := coretranslate.MetaSettings(m).Available()

	// SSR 埋め込み meta の policies は upstream HtmlTemplateService と同じく
	// packDetailed 相当 (= DEFAULT_POLICIES に instance.policies を上書き) に
	// する。DefaultPolicies() 固定だと admin/roles/update-default-policies や
	// update-meta の変更が client に一切反映されない。frontend の instance.ts は
	// data-generated-at が localStorage の instanceCachedAt より新しいと SSR 値で
	// cache を上書きし、以後 1 時間 /api/meta を再取得しないため、誤った policies
	// が恒久的に居座る。
	mergedPolicies := role.MergeMetaPolicies(m.Policies)

	// 有効な広告。本家も埋め込みの meta に packDetailed を使い、/api/meta と同じ
	// 広告を入れる (HtmlTemplateService)。以前は常に空で、入口の画面は /api/meta を
	// 取り直して広告を得ていたが、#3967 で埋め込みを採ったときは取り直さなくなった。
	// 射影は /api/meta と共有し、取得に失敗したら /api/meta と同じく空にする
	// (HTML の描画は止めない)。
	ads := meta.ActiveAds(adRepo, time.Now())

	resp := map[string]any{
		"maintainerName":  m.MaintainerName,
		"maintainerEmail": m.MaintainerEmail,
		"version":         cfg.Version,
		// /api/meta と同じく mk-go の実装バージョンを additive に出す (#2274)。
		// SSR 埋め込みにも載せることで、about 系ページが fetchInstance を
		// 待たずに表示できる。
		"mkGoVersion": config.MkGoVersion,
		// /api/meta と同じ additive field (#2700)。
		"mkGoCommit":                config.MkGoCommit,
		"name":                      m.Name,
		"shortName":                 m.ShortName,
		"uri":                       cfg.URL,
		"description":               m.Description,
		"langs":                     m.Langs,
		"disableRegistration":       m.DisableRegistration || m.RegistrationClosed,
		"emailRequiredForSignup":    m.EmailRequiredForSignup,
		"approvalRequiredForSignup": m.ApprovalRequiredForSignup,
		// 「受け付けない」(#3186)。入口と登録画面が表示の分岐に使う。
		"registrationClosed": m.RegistrationClosed,
		// 申請フォームの定義 (#2570)。**ここに載せ忘れると申請が完了不能になる** —
		// instance.ts は SSR 埋め込みを localStorage cache より優先し、以後 1 時間
		// /api/meta を再取得しない。申請ページは定義を空と見て answers を 0 件送り、
		// サーバーは定義どおりの件数を期待するので FORM_CHANGED で弾き続ける。
		// 「再読み込みしてやり直してください」と出るが、再読み込みしても直らない。
		"signupApplicationForm": ssrJSONArray(m.SignupApplicationForm),
		// 登録 username の最小文字数 (#3015)。**ここに載せ忘れると、登録
		// フォームが最大 1 時間「1 文字以上」として振る舞う** — 上と同じ理由で
		// SSR 埋め込みが localStorage cache を上書きする。事前チェックは通るのに
		// `username/available` が false を返すので、利用者には理由の分からない
		// 「利用できません」だけが出る。
		"minimumUsernameLength": signup.EffectiveMinimumUsernameLength(m),
		// notes/create の pluginOptions を受け取るプラグインの名前 (#4202)。
		// **ここに載せ忘れると、投稿フォームが最大 1 時間、どのプラグインの指定も
		// 出さない** (上と同じ理由で SSR 埋め込みが localStorage cache を上書きする)。
		"noteDeliveryPlugins":       meta.NoteDeliveryPluginNames(noteDeliveryPlugins),
		"enableHcaptcha":            m.EnableHcaptcha,
		"hcaptchaSiteKey":           m.HcaptchaSiteKey,
		"enableRecaptcha":           m.EnableRecaptcha,
		"recaptchaSiteKey":          m.RecaptchaSiteKey,
		"enableTurnstile":           m.EnableTurnstile,
		"turnstileSiteKey":          m.TurnstileSiteKey,
		"themeColor":                m.ThemeColor,
		"bannerUrl":                 m.BannerURL,
		"backgroundImageUrl":        m.BackgroundImageURL,
		"logoImageUrl":              m.LogoImageURL,
		"iconUrl":                   m.IconURL,
		"cacheRemoteFiles":          m.CacheRemoteFiles,
		"enableServiceWorker":       m.EnableServiceWorker,
		"swPublickey":               m.SwPublicKey,
		"serverRules":               m.ServerRules,
		"maxNoteTextLength":         3000,
		"tosUrl":                    m.TermsOfServiceURL,
		"repositoryUrl":             m.RepositoryURL,
		"feedbackUrl":               m.FeedbackURL,
		"impressumUrl":              m.ImpressumURL,
		"privacyPolicyUrl":          m.PrivacyPolicyURL,
		"inquiryUrl":                m.InquiryURL,
		"federation":                m.Federation,
		"defaultLightTheme":         meta.PackTheme(m.DefaultLightTheme),
		"defaultDarkTheme":          meta.PackTheme(m.DefaultDarkTheme),
		"serverErrorImageUrl":       m.ServerErrorImageURL,
		"notFoundImageUrl":          m.NotFoundImageURL,
		"infoImageUrl":              m.InfoImageURL,
		"app192IconUrl":             m.App192IconURL,
		"app512IconUrl":             m.App512IconURL,
		"mascotImageUrl":            mascot,
		"translatorAvailable":       translatorAvailable,
		"enableEmail":               m.EnableEmail,
		"enableUrlPreview":          m.URLPreviewEnabled,
		"ads":                       ads,
		"notesPerOneAd":             m.NotesPerOneAd,
		"mediaProxy":                cfg.MediaProxy,
		"cacheRemoteSensitiveFiles": m.CacheRemoteSensitiveFiles,
		"requireSetup":              setup.RequireSetup(m),
		"singleUserMode":            m.SingleUserMode,
		// /api/meta と同じ理由で常に false (#2700)。frontend の instance cache を
		// 上書きする経路なので、片側だけ設定値に戻すと /api/meta と食い違う。
		"providesTarball":              cfg.ProvidesTarball(),
		"maxFileSize":                  cfg.MaxFileSize,
		"proxyAccountName":             resolveProxyAccountNameForSSR(proxyAccountResolver),
		"noteSearchableScope":          meta.NoteSearchableScope(cfg.FulltextSearch, cfg.Meilisearch),
		"enableMcaptcha":               m.EnableMcaptcha,
		"mcaptchaSiteKey":              m.McaptchaSiteKey,
		"mcaptchaInstanceUrl":          m.McaptchaInstanceURL,
		"enableTestcaptcha":            m.EnableTestcaptcha,
		"sentryForFrontend":            sentryForFrontendForSSR(cfg.SentryForFrontend),
		"googleAnalyticsMeasurementId": m.GoogleAnalyticsMeasurementID,
		"clientOptions":                clientOptionsJSON(m.ClientOptions),
		"policies":                     mergedPolicies,
		"features": map[string]any{
			"registration":              !m.DisableRegistration && !m.RegistrationClosed,
			"emailRequiredForSignup":    m.EmailRequiredForSignup,
			"approvalRequiredForSignup": m.ApprovalRequiredForSignup,
			"localTimeline":             meta.PolicyBool(mergedPolicies, "ltlAvailable"),
			"globalTimeline":            meta.PolicyBool(mergedPolicies, "gtlAvailable"),
			"hcaptcha":                  m.EnableHcaptcha,
			"recaptcha":                 m.EnableRecaptcha,
			"turnstile":                 m.EnableTurnstile,
			"objectStorage":             m.UseObjectStorage,
			"serviceWorker":             m.EnableServiceWorker,
			"miauth":                    true,
		},
	}
	// 分割アップロードの能力告知 (#2313)。frontend の instance.ts は SSR 埋め込みを
	// localStorage cache より優先し、以後 1 時間 /api/meta を再取得しない。ここに
	// 載せ忘れると、admin が有効にしても client は最大 1 時間 従来の単発
	// アップロードに倒れ続ける (100MB 超はリバースプロキシで弾かれる)。
	// 判定関数は /api/meta と同じものを配線して値が食い違わないようにする。
	if chunkedUpload != nil {
		if chunkSize, ok := chunkedUpload(); ok {
			resp["chunkedUpload"] = map[string]any{"chunkSize": chunkSize}
		}
	}

	data, err := json.Marshal(resp)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// proxyAccountNames resolves the username of the system_account with
// type='proxy' (its Resolve is the meta.ProxyAccountResolver the meta and
// nodeinfo handlers and the frontend HTML share). Read-only: if the row does
// not exist yet (_, false) is returned.
// 本家TSのsystemAccountService.fetchは未存在時に自動作成するが、/api/metaの
// 副作用としてシステムアカウントが勝手に生成されるのを避けるため、Go側は
// 明示セットアップ経路 (admin系エンドポイント) に生成を寄せている。
//
// A name once found is kept until DropLocal.
// HTML を返すたび・/api/meta と /nodeinfo を組み立てるたびに system_account を
// 引いていた (#4276)。システムアカウントの行と利用者名は作った後に変わらない
// (本家も作った後は変えない) ので、見つかった名前はプロセスの中に持つ。まだ無い
// ときは持たず、次の要求で引き直す。別のプロセスが作ったものも、そこで見える。
// キャッシュの一覧 (docs/architecture.md 4.4) に登録し、DropLocal で捨てる。
type proxyAccountNames struct {
	saRepo   repository.SystemAccountRepository
	userRepo repository.UserRepository

	mu    sync.Mutex
	found *string
	// gen は DropLocal のたびに進む。読み始めた後に捨てられたら、読んだ名前を
	// 保存しない。
	gen uint64
}

func newProxyAccountNames(saRepo repository.SystemAccountRepository, userRepo repository.UserRepository) *proxyAccountNames {
	return &proxyAccountNames{saRepo: saRepo, userRepo: userRepo}
}

// Resolve returns the proxy account's username. A lookup that fails is
// reported like a missing account; use Lookup to tell them apart.
func (p *proxyAccountNames) Resolve() (string, bool) {
	name, ok, _ := p.Lookup()
	return name, ok
}

// Lookup is Resolve that returns an error when the account could not be read.
// 「まだ無い」は (_, false, nil)。
func (p *proxyAccountNames) Lookup() (string, bool, error) {
	p.mu.Lock()
	if p.found != nil {
		name := *p.found
		p.mu.Unlock()
		return name, true, nil
	}
	gen := p.gen
	p.mu.Unlock()
	sa, err := p.saRepo.FindByType("proxy")
	if err != nil && !repository.IsNotFound(err) {
		return "", false, err
	}
	if err != nil || sa == nil {
		return "", false, nil
	}
	user, err := p.userRepo.FindByID(sa.UserID)
	if err != nil && !repository.IsNotFound(err) {
		return "", false, err
	}
	if err != nil || user == nil {
		return "", false, nil
	}
	name := user.Username
	p.mu.Lock()
	if p.gen == gen {
		p.found = &name
	}
	p.mu.Unlock()
	return name, true, nil
}

// DropLocal forgets the name found, so the next Resolve reads it again. No
// other process is told.
func (p *proxyAccountNames) DropLocal() {
	p.mu.Lock()
	p.found = nil
	p.gen++
	p.mu.Unlock()
}

// resolveProxyAccountNameForSSR resolves the proxy account name for the
// SSR-embedded meta JSON. Mirrors the behavior of resolveProxyAccountName
// in the meta package; returns nil when the resolver is absent or lookup
// fails so the JSON field serializes as null.
func resolveProxyAccountNameForSSR(r meta.ProxyAccountResolver) any {
	if r == nil {
		return nil
	}
	name, ok := r()
	if !ok {
		return nil
	}
	return name
}

// sentryForFrontendForSSR normalizes config.SentryForFrontend for SSR embed.
// Empty map == null (TS: `?? null`).
func sentryForFrontendForSSR(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

// clientOptionsJSON normalizes a jsonb byte slice into map[string]any.
func clientOptionsJSON(raw []byte) any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// manifestJSON generates a PWA manifest.json response.
// TSバックエンドの manifestHandler と同等。meta.app192IconUrl /
// app512IconUrl が設定されていれば PWA icons に反映し、
// meta.manifestJsonOverride が valid JSON object なら最後に deep merge する。
func manifestJSON(cfg *config.Config, metaRepo repository.MetaRepository) echo.HandlerFunc {
	return func(c *echo.Context) error {
		m, _ := metaRepo.Fetch()
		name := cfg.URL
		shortName := cfg.URL
		themeColor := defaultThemeColor
		icon192 := "/static-assets/icons/192.png"
		icon512 := "/static-assets/icons/512.png"
		if m != nil {
			if m.Name != nil && *m.Name != "" {
				name = *m.Name
			}
			if m.ShortName != nil && *m.ShortName != "" {
				shortName = *m.ShortName
			} else if m.Name != nil && *m.Name != "" {
				shortName = *m.Name
			}
			if m.ThemeColor != nil && *m.ThemeColor != "" {
				themeColor = *m.ThemeColor
			}
			// meta の app icon URL が設定されていればそちらを優先
			if m.App192IconURL != nil && *m.App192IconURL != "" {
				icon192 = *m.App192IconURL
			}
			if m.App512IconURL != nil && *m.App512IconURL != "" {
				icon512 = *m.App512IconURL
			}
		}
		manifest := map[string]any{
			"short_name": shortName,
			"name":       name,
			"start_url":  "/",
			"display":    "standalone",
			// PWA を起動したときに OS が出す画面の背景。upstream は #313a42 だが、
			// 続けて出る起動画面の夜空と色をつなげるため、夜空の色にした
			"background_color": "#0a112e",
			"theme_color":      themeColor,
			"icons": []map[string]any{
				{"src": icon192, "sizes": "192x192", "type": "image/png", "purpose": "maskable"},
				{"src": icon512, "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
				// purpose 省略時のデフォルトも "any" だが、upstream と値レベルで
				// 揃えるため明示する (差分比較ハーネスで拾われるため)。
				{"src": "/static-assets/splash.png", "sizes": "300x300", "type": "image/png", "purpose": "any"},
			},
			"share_target": map[string]any{
				"action":  "/share/",
				"method":  "GET",
				"enctype": "application/x-www-form-urlencoded",
				"params": map[string]any{
					"title": "title",
					"text":  "text",
					"url":   "url",
				},
			},
			// Android のランチャー長押しショートカット。upstream と同じく
			// safemode 起動だけを持つ。
			"shortcuts": []map[string]any{
				{"name": "Safemode", "url": "/?safemode=true"},
			},
		}
		// manifestJsonOverride: meta テーブルに保存された JSON を最後に重ね書き。
		// 不正な JSON は warn を出してスキップ ('{}' デフォルトはノーオペ)。
		if m != nil && m.ManifestJSONOverride != "" && m.ManifestJSONOverride != "{}" {
			var override map[string]any
			if err := json.Unmarshal([]byte(m.ManifestJSONOverride), &override); err != nil {
				slog.Warn("manifest.json override is not valid JSON, ignoring", "err", err)
			} else {
				deepMergeManifest(manifest, override)
			}
		}
		c.Response().Header().Set("Cache-Control", "max-age=300")
		return c.JSON(http.StatusOK, manifest)
	}
}

// deepMergeManifest merges src on top of dst in-place.
// マップは再帰的に merge し、それ以外 (配列・スカラー) は src で上書きする。
// PWA manifest はネスト浅いので深さ無制限の単純実装で十分。
func deepMergeManifest(dst, src map[string]any) {
	for k, v := range src {
		if existing, ok := dst[k]; ok {
			if dstMap, ok1 := existing.(map[string]any); ok1 {
				if srcMap, ok2 := v.(map[string]any); ok2 {
					deepMergeManifest(dstMap, srcMap)
					continue
				}
			}
		}
		dst[k] = v
	}
}

// newViteProxy creates a reverse proxy handler that forwards requests to
// the Vite dev server. フロントエンドの開発サーバーへのプロキシ。
func newViteProxy(target string) echo.HandlerFunc {
	remote, err := url.Parse(target)
	if err != nil {
		panic("invalid vite proxy target: " + target)
	}
	// **`Director` は Go 1.26 で非推奨**なので `Rewrite` を使う。
	//
	// `SetURL` は宛先へ向けるだけでなく **Host ヘッダも target のものへ揃える**
	// ので、`Director` 版の `req.Host = remote.Host` に相当する代入は要らない
	// (足しても同じ値で、変異検証でも差が出なかった)。
	//
	// **`Rewrite` は X-Forwarded-* を落としてから呼ばれる。**
	// `NewSingleHostReverseProxy` + `Director` では `ServeHTTP` が
	// `X-Forwarded-For` を自動で足していたので `SetXForwarded()` で付け直すが、
	// **等価ではない** (実測) — (1) `Director` 版は client 由来の値へ**追記**して
	// いたのに対しこちらは観測した RemoteAddr で**置換**する、(2) `X-Forwarded-Host`
	// と `X-Forwarded-Proto` を**新たに送る**、(3) client が送ってきた `Forwarded`
	// ヘッダは**削除される**。(1)-(3) はどれも詐称ヘッダを dev server へ流さない
	// 方向なのでこちらを採る。
	//
	// **(4) ヘッダ以外にもう 1 つある。** `Rewrite` 経路では `ServeHTTP` が
	// `cleanQueryParams` を**無条件に**通すので、`;` や不正な `%` を含む query は
	// その param が落ちる (`Director` 経路は `outreq.Form != nil` のときだけで、
	// ここでは常に nil)。Vite が使う `?vue&type=style` / `?v=<hash>` 形式では
	// 無変化であることを実測で確認済み。
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(remote)
			r.SetXForwarded()
		},
	}

	return func(c *echo.Context) error {
		proxy.ServeHTTP(c.Response(), c.Request())
		return nil
	}
}

// ssrJSONArray renders a JSONB column as an array for the embedded meta,
// falling back to an empty array. api/meta の jsonArrayOrEmpty と同じ契約。
func ssrJSONArray(raw datatypes.JSON) any {
	if len(raw) == 0 {
		return []any{}
	}
	var out []any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return []any{}
	}
	return out
}

// inlineOrLinkCSS renders the bootloader stylesheet, falling back to a URL
// reference when the file could not be read (#2551)。
//
// upstream base.tsx も同じ形で、読めたときだけ `<style>` に落とす。
func inlineOrLinkCSS(css, href string) string {
	if css == "" {
		return fmt.Sprintf(`<link rel="stylesheet" href="%s">`, href) + "\n"
	}
	return "<style>" + css + "</style>\n"
}

// inlineOrLinkJS is inlineOrLinkCSS for the bootloader script.
func inlineOrLinkJS(js, src string) string {
	if js == "" {
		return fmt.Sprintf(`<script src="%s"></script>`, src)
	}
	return "<script>" + js + "</script>"
}
