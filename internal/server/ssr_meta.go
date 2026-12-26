package server

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/meta"
	"github.com/elythia-network/elythia/internal/config"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/frontendutil"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/notesummary"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// ssrMetaHandler serves the SPA shell with entity-specific <meta> tags for the
// public permalink routes (`/@user`, `/notes/:id`, ...).
//
// upstream は ClientServerService がこれらのパスを JSX で SSR し、OGP と
// `misskey:*` の meta を埋める。クローラや Discord / Slack のリンク展開は
// JavaScript を実行しないので、SPA shell をそのまま返すとどのページも
// インスタンス名しか読めない。
//
// 対象が見つからないときは meta 無しの素の shell を 200 で返す。upstream も
// 同じで、404 にするのは frontend の役目 (ページ内で「見つかりません」を出す)。
// DB の障害で読めないときは、noindex と no-store を付ける (renderUnavailable)。
type ssrMetaHandler struct {
	cfg           *config.Config
	metaRepo      repository.MetaRepository
	proxyResolver meta.ProxyAccountResolver
	chunkedUpload meta.ChunkedUploadCapability
	setup         *meta.SetupDetector
	adRepo        repository.AdRepository
	clientEntry   frontendutil.ClientEntryInfo
	loader        frontendutil.LoaderAssets
	// browser is what the enabled plugins ask the browser to allow (#4477)。
	// 通常の SPA shell と同じ CSP を出す。
	browser pluginBrowserPolicy

	userRepo      repository.UserRepository
	noteRepo      repository.NoteRepository
	piningRepo    repository.UserNotePiningRepository
	pageRepo      repository.PageRepository
	clipRepo      repository.ClipRepository
	flashRepo     repository.FlashRepository
	galleryRepo   repository.GalleryRepository
	driveFileRepo repository.DriveFileRepository
	channelRepo   repository.ChannelRepository
	reversiRepo   repository.ReversiRepository
	announceRepo  repository.AnnouncementRepository
	// idGen は drive file の pack (createdAt の復元) に要る。
	idGen id.Generator
	// entityPacker は entity を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3796)。組み立てで渡す。
	entityPacker *entity.Packer
	// noteDelivery はプラグインが配送先を絞ったノートを見分ける (#4199)。nil なら
	// 絞らない。渡し忘れをビルドで止めるため、構築子の引数で受ける。
	noteDelivery *notedelivery.Registry
	// clientCtx はページの HTML に埋める中身を、未ログインの API と同じ関数で組む
	// (#4271)。
	clientCtx ssrClientCtx
}

// ssrClientCtx packs the entity a permalink page embeds as misskey_clientCtx
// (#4271). Each function must be the signed-out form of the matching API
// (notes/show, users/show, clips/show) and return false whenever that API
// answers with an error. A nil function embeds nothing.
//
// 本家は利用者・ノート・クリップのページに、pack した実体を
// `<script type="application/json" id="misskey_clientCtx">` で入れ、frontend は
// ログインしていないときだけそれで描く (server-context.ts)。無いと JS を読み終えて
// から API を 1 往復待つ。
//
// **HTML の側で組み立てない。** OGP と違い本文・添付をすべて含むので、未ログインに
// 伏せる規則が API とずれると、伏せたはずの中身が HTML から読める。
type ssrClientCtx struct {
	Note func(ctx context.Context, noteID string) (any, bool)
	User func(ctx context.Context, userID string) (any, bool)
	Clip func(clipID string) (any, bool)
}

// ssrMetaDeps carries the repositories the permalink pages read from.
// 引数で並べると 10 個を超えて取り違えても型が通ってしまうので、名前で渡す。
type ssrMetaDeps struct {
	User         repository.UserRepository
	Note         repository.NoteRepository
	Pining       repository.UserNotePiningRepository
	Page         repository.PageRepository
	Clip         repository.ClipRepository
	Flash        repository.FlashRepository
	Gallery      repository.GalleryRepository
	Drive        repository.DriveFileRepository
	Channel      repository.ChannelRepository
	Reversi      repository.ReversiRepository
	Announcement repository.AnnouncementRepository
	// IDGen は drive file の pack (createdAt の復元) に要る。
	IDGen id.Generator
	// Browser is what the enabled plugins ask the browser to allow (#4477).
	Browser pluginBrowserPolicy
}

// newSSRMetaHandler builds the permalink SSR meta handler. entityPacker is the
// Packer this ssrMetaHandler packs entities with (#3796); 無いとファイルの url
// などを生のまま返すので、構築子の必須の引数で受ける (#3823)。
func newSSRMetaHandler(
	cfg *config.Config,
	metaRepo repository.MetaRepository,
	proxyResolver meta.ProxyAccountResolver,
	chunkedUpload meta.ChunkedUploadCapability,
	setup *meta.SetupDetector,
	adRepo repository.AdRepository,
	deps ssrMetaDeps,
	entityPacker *entity.Packer,
	noteDelivery *notedelivery.Registry,
	clientCtx ssrClientCtx,
) *ssrMetaHandler {
	return &ssrMetaHandler{
		cfg:           cfg,
		metaRepo:      metaRepo,
		proxyResolver: proxyResolver,
		chunkedUpload: chunkedUpload,
		setup:         setup,
		adRepo:        adRepo,
		clientEntry:   clientEntryFor(cfg),
		loader:        loaderAssetsFor(cfg),
		browser:       deps.Browser,
		userRepo:      deps.User,
		noteRepo:      deps.Note,
		piningRepo:    deps.Pining,
		pageRepo:      deps.Page,
		clipRepo:      deps.Clip,
		flashRepo:     deps.Flash,
		galleryRepo:   deps.Gallery,
		driveFileRepo: deps.Drive,
		channelRepo:   deps.Channel,
		reversiRepo:   deps.Reversi,
		announceRepo:  deps.Announcement,
		idGen:         deps.IDGen,
		entityPacker:  entityPacker,
		noteDelivery:  noteDelivery,
		clientCtx:     clientCtx,
	}
}

// clientCtxJSON renders {key: v} for the misskey_clientCtx script element, or
// "" when pack is nil or declines (= the API would answer with an error).
//
// `</script>` や `<!--` で要素から抜けられないよう、`<` `>` `&` と U+2028 / U+2029 を
// エスケープする (本家の htmlSafeJsonStringify と同じ文字)。
func clientCtxJSON(key string, pack func() (any, bool)) string {
	v, ok := pack()
	if !ok {
		return ""
	}
	b, err := json.Marshal(map[string]any{key: v})
	if err != nil {
		return ""
	}
	return escapeJSONForScript(string(b))
}

// noteClientCtx is the misskey_clientCtx of the note page.
//
// 作者がリモートのノートも埋める。notes/show は作者を UserLite で包み、#943 の
// カウントの取得 (users/show の単体の形だけが行う) は走らない。
func (h *ssrMetaHandler) noteClientCtx(ctx context.Context, noteID string) string {
	if h.clientCtx.Note == nil {
		return ""
	}
	return clientCtxJSON("note", func() (any, bool) { return h.clientCtx.Note(ctx, noteID) })
}

// userClientCtx is the misskey_clientCtx of the user page. It embeds nothing
// for a remote user.
//
// **リモートの利用者には埋めない (本家と違う)。** users/show はリモートの利用者の
// カウントを相手のサーバーから取り直す (#943、Elythia 独自)。HTML で同じ関数を通すと、
// キャッシュに無いとき HTML の応答がその取得を最大 2 秒待ち、ログインしている人も
// クローラも待たされる。クローラの取得でも相手への要求が出る。本家の pack は取りに
// 行かないので、本家はリモートの利用者にも埋める。埋めなければ frontend は今までどおり
// users/show を呼ぶので、表示は変わらない。除外の条件は、users の packSingle が
// #943 の取得を行う条件 (作者のホストが空でない) と揃えている。あちらを変えるときは
// ここも見直す。
func (h *ssrMetaHandler) userClientCtx(ctx context.Context, u *model.User) string {
	if h.clientCtx.User == nil || u == nil || remoteHost(u.Host) {
		return ""
	}
	return clientCtxJSON("user", func() (any, bool) { return h.clientCtx.User(ctx, u.ID) })
}

// clipClientCtx is the misskey_clientCtx of the clip page.
func (h *ssrMetaHandler) clipClientCtx(clipID string) string {
	if h.clientCtx.Clip == nil {
		return ""
	}
	return clientCtxJSON("clip", func() (any, bool) { return h.clientCtx.Clip(clipID) })
}

// render serves the shell with the given per-page overrides.
func (h *ssrMetaHandler) render(c *echo.Context, ov shellOverrides) error {
	return renderFrontendShell(c, h.cfg, h.metaRepo, h.proxyResolver, h.chunkedUpload, h.setup, h.adRepo, h.noteDelivery.Names, h.clientEntry, h.loader, ov, h.browser)
}

// renderPlain serves the shell without any page-specific override. 対象が
// 見つからないときに使う (upstream も 404 にせず素の shell を返す)。
func (h *ssrMetaHandler) renderPlain(c *echo.Context) error {
	return h.render(c, shellOverrides{})
}

// renderBareShell serves the shell for content we decided not to describe
// (未ログインには見せない設定、凍結、非公開 visibility など)。**リモート由来なら
// noindex は残す** (#3030)。
//
// `userHead` は「リモートのプロフィールを自インスタンスの URL で検索結果に
// 出さない」ために noindex を出すが、**中身を出さない分岐では `userHead` ごと
// 落ちていた**ので、その意図が効いていなかった。`ugcVisibilityForVisitor` の
// DB 既定は `local` なので、**既定の構成ではリモートの permalink が 1 つも
// noindex になっていなかった** (実測)。
//
// ローカル側は対象外 — 未ログインに見せない構成 (`none`) では upstream 同様
// robots.txt の `Disallow: /@` / `/notes` が受け持つ。
func (h *ssrMetaHandler) renderBareShell(c *echo.Context, remote bool) error {
	return h.render(c, shellOverrides{NoIndex: remote})
}

// ssrReadFailed reports whether err is a failed read, not a missing row, and
// logs it.
func ssrReadFailed(what string, err error) bool {
	if err == nil || repository.IsNotFound(err) {
		return false
	}
	slog.Error("ssr: lookup failed", "what", what, "err", err)
	return true
}

// renderUnavailable serves the shell for a page whose row could not be read
// (#4581).
//
// 行が無いときの素の shell を返すと、公開・非公開やリモートかどうかが分からないまま
// noindex の無い HTML が中継のキャッシュに残り、クローラがそれを覚える。中身は SPA が
// API から描き直すので、status は 200 のままにする。
func (h *ssrMetaHandler) renderUnavailable(c *echo.Context) error {
	return h.render(c, shellOverrides{NoIndex: true, CacheControl: "no-store"})
}

// noteIsRemote reports whether the note came from another instance.
//
// **2 つのフィールドを見る (#3030)。** `note.User` は Preload 依存なので nil に
// なりうる。`note.userHost` は作成時に `user.host` を写した値で原則欠けないが、
// 片方だけを見る形にすると「中身を出さない分岐」と「完全に描く経路」で判定が
// 変わる余地が残るので、両方見て経路差を作らない。
func noteIsRemote(note *model.Note) bool {
	if note == nil {
		return false
	}
	return remoteHost(note.UserHost) || (note.User != nil && remoteHost(note.User.Host))
}

// metaTag builds a `<meta name=... content=...>` line. content は必ず escape する
// (username / note text は攻撃者が持ち込める)。
func metaTag(name, content string) string {
	return `<meta name="` + name + `" content="` + stdhtml.EscapeString(content) + `">` + "\n"
}

func propertyTag(property, content string) string {
	return `<meta property="` + property + `" content="` + stdhtml.EscapeString(content) + `">` + "\n"
}

func linkTag(rel, typ, href string) string {
	s := `<link rel="` + rel + `"`
	if typ != "" {
		s += ` type="` + typ + `"`
	}
	return s + ` href="` + stdhtml.EscapeString(href) + `">` + "\n"
}

// permalink ごとの Cache-Control。upstream ClientServerService が
// ハンドラ単位で出している値をそのまま持つ。
const (
	ssrPermalinkCacheControl = "public, max-age=15"
	ssrArchiveCacheControl   = "public, max-age=3600"
)

// remoteHost reports whether host identifies another instance.
// nil / 空文字はローカル (`user.host` / `note.userHost` の DB 表現)。
func remoteHost(host *string) bool {
	return host != nil && *host != ""
}

// robotsTagsFor returns the X-Robots-Tag values upstream emits for a profile.
// meta 版 (userHead) と両方出すのが upstream の挙動で、ヘッダー版は HTML を
// 解析しないクローラにも効く。
func robotsTagsFor(p *model.UserProfile) []string {
	if p == nil || !p.PreventAiLearning {
		return nil
	}
	return []string{"noimageai", "noai"}
}

// profileOf loads the profile row that carries the crawler preferences.
// 見つからなければ nil (upstream は profile 必須だが、mk-go では
// user だけ存在する経路があり得るので落とさない)。
//
// 読めなかったときは、noindex と学習利用の拒否を付けたプロフィールを返す。設定が
// 分からないまま nil にすると、拒否している人のページから印が消え、クローラは次に
// 来るまでそれを覚える (#4581)。説明や url などは空なので、ページには出ない。
func (h *ssrMetaHandler) profileOf(userID string) *model.UserProfile {
	if h.userRepo == nil || userID == "" {
		return nil
	}
	p, err := h.userRepo.FindProfileByUserID(userID)
	if repository.IsNotFound(err) {
		return nil
	}
	if err != nil {
		slog.Error("ssr: profile lookup failed", "userId", userID, "err", err)
		return &model.UserProfile{UserID: userID, NoCrawle: true, PreventAiLearning: true}
	}
	return p
}

// userHead builds the meta block shared by every page that belongs to a user.
// upstream の各 view (user.tsx / note.tsx / page.tsx ...) が共通で出すもの。
//
// forceNoindex はページ側の追加条件 (note.tsx の isRenote) を渡す。
func userHead(u *model.User, p *model.UserProfile, forceNoindex bool) string {
	var sb strings.Builder
	// user が埋まっていなくても、robots の指示は出す (#3030、#4581)。`note.User` は
	// Preload 依存で、clip などの作者は行が無いと nil になるので、nil のときだけ
	// noindex や noai が落ちる、という経路差を作らない。
	if u != nil {
		sb.WriteString(metaTag("misskey:user-username", u.Username))
		sb.WriteString(metaTag("misskey:user-id", u.ID))
	}
	// remote user は自インスタンスの URL を正規とみなされないよう noindex。
	// upstream user.tsx の `props.user.host != null` 分岐と同じ。
	if forceNoindex || (u != nil && remoteHost(u.Host)) || (p != nil && p.NoCrawle) {
		sb.WriteString(metaTag("robots", "noindex"))
	}
	// 学習利用の拒否。upstream と同じく noimageai と noai を並べる。
	// **モデルの既定は true** なので、明示的に許可した利用者以外は出る。
	if p != nil && p.PreventAiLearning {
		sb.WriteString(metaTag("robots", "noimageai"))
		sb.WriteString(metaTag("robots", "noai"))
	}
	return sb.String()
}

// visibleToVisitor reports whether an anonymous visitor may be shown metadata
// for content owned by a user on `host` (nil / "" = local).
//
// upstream ClientServerService は user / note の SSR で
// `ugcVisibilityForVisitor === 'all' || (=== 'local' && host == null)` を条件に
// している。permalink はログイン不要で誰でも叩けるので、ここを見ないと
// 「未ログインには見せない」設定にしてもリンク展開やクローラには本文の要約や
// プロフィール文が渡ってしまう。
//
// DB の既定値は 'local' なので、未設定・未知の値は 'local' として扱う。
func (h *ssrMetaHandler) visibleToVisitor(host *string) bool {
	m, err := h.metaRepo.Fetch()
	if err != nil || m == nil {
		return false
	}
	switch m.UgcVisibilityForVisitor {
	case "all":
		return true
	case "none":
		return false
	default:
		return host == nil || *host == ""
	}
}

// federationEnabled mirrors upstream の `props.federationEnabled`.
// 連合していないインスタンスで AP の URI を広告しても意味が無いので、
// rel="alternate" の出し分けに使う。
func (h *ssrMetaHandler) federationEnabled() bool {
	m, err := h.metaRepo.Fetch()
	if err != nil || m == nil {
		return false
	}
	return m.Federation != "none"
}

// userAlternateLinks emits the AP / canonical links upstream user.tsx puts in
// its metaSlot. sub パス (`/@alice/following` 等) では出さない。
func (h *ssrMetaHandler) userAlternateLinks(u *model.User, p *model.UserProfile, isSub bool) string {
	if u == nil || isSub || !h.federationEnabled() {
		return ""
	}
	var sb strings.Builder
	if u.Host == nil || *u.Host == "" {
		sb.WriteString(linkTag("alternate", "application/activity+json", h.cfg.URL+"/users/"+u.ID))
	}
	if u.URI != nil && *u.URI != "" {
		sb.WriteString(linkTag("alternate", "application/activity+json", *u.URI))
	}
	if p != nil && p.URL != nil && *p.URL != "" {
		sb.WriteString(linkTag("alternate", "text/html", *p.URL))
	}
	return sb.String()
}

// noteAlternateLinks emits the AP links upstream note.tsx puts in its metaSlot.
// ローカルノートは自分の AP URI を、リモートノートは originating server の URI を
// 指す (どちらも「この HTML の AP 版はこれ」を示す)。
func (h *ssrMetaHandler) noteAlternateLinks(note *model.Note) string {
	if note == nil || !h.federationEnabled() {
		return ""
	}
	var sb strings.Builder
	if note.UserHost == nil || *note.UserHost == "" {
		sb.WriteString(linkTag("alternate", "application/activity+json", h.cfg.URL+"/notes/"+note.ID))
	}
	if note.URI != nil && *note.URI != "" {
		sb.WriteString(linkTag("alternate", "application/activity+json", *note.URI))
	}
	return sb.String()
}

// meLinks emits `<link rel="me">` for the profile fields that hold a URL.
// upstream user.tsx と同じく http(s) で始まる値だけを対象にする
// (rel=me は所有証明に使われるので、任意文字列を混ぜない)。
func meLinks(p *model.UserProfile) string {
	if p == nil || len(p.Fields) == 0 {
		return ""
	}
	var fields []struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(p.Fields, &fields); err != nil {
		return ""
	}
	var sb strings.Builder
	for _, f := range fields {
		if strings.HasPrefix(f.Value, "http://") || strings.HasPrefix(f.Value, "https://") {
			sb.WriteString(linkTag("me", "", f.Value))
		}
	}
	return sb.String()
}

// instanceName returns the name used in the `<title>` suffix.
func (h *ssrMetaHandler) instanceName() string {
	m, err := h.metaRepo.Fetch()
	if err == nil && m != nil && m.Name != nil && *m.Name != "" {
		return *m.Name
	}
	return config.DisplayName
}

// pageTitle mirrors upstream の `title={`${x} | ${instanceName}`}`.
func (h *ssrMetaHandler) pageTitle(head string) string {
	return head + " | " + h.instanceName()
}

// absoluteURL makes a site-relative URL absolute.
//
// OGP を読むのは別 origin のクローラなので、相対 URL では解決できない
// (local drive の URL が相対になる、#2527 と同じ罠。identicon は #4095 から絶対 URL)。
func (h *ssrMetaHandler) absoluteURL(u string) string {
	if u == "" || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	return strings.TrimSuffix(h.cfg.URL, "/") + "/" + strings.TrimPrefix(u, "/")
}

// avatarURL resolves the OGP image for a user. (*entity.Packer).IdenticonURL が
// proxy 化と identicon fallback をまとめて面倒を見る (#1529 / #710)。
func (h *ssrMetaHandler) avatarURL(u *model.User) string {
	if u == nil {
		return ""
	}
	return h.absoluteURL(h.entityPacker.IdenticonURL(u))
}

// filesOf packs the drive files attached to a note / gallery post.
// 見つからない ID は黙って落とす (削除済みファイルで OGP 全体を落とさない)。
func (h *ssrMetaHandler) filesOf(ids []string) []entity.DriveFileEntity {
	if h.driveFileRepo == nil || len(ids) == 0 {
		return nil
	}
	rows, err := h.driveFileRepo.FindByIDs(ids)
	if err != nil {
		return nil
	}
	byID := make(map[string]*model.DriveFile, len(rows))
	for _, f := range rows {
		byID[f.ID] = f
	}
	// fileIds の順序が添付順なので、その順で並べ直す (og:image の 1 枚目が
	// リンク展開のサムネイルになる)。
	out := make([]entity.DriveFileEntity, 0, len(ids))
	for _, fid := range ids {
		if f, ok := byID[fid]; ok {
			out = append(out, h.entityPacker.PackDriveFile(f, h.idGen))
		}
	}
	return out
}

// noteSummary reproduces upstream の getNoteSummary(packed note)。
//
// reply / renote は upstream では pack 済み (viewer=null) なので、公開でない
// ものは `isHidden` として `(⛔)` に落ちる。ここでも同じ扱いにして、本文が
// permalink 経由で漏れないようにする ([[note_embed_depth_visibility_gate_invariant]])。
func (h *ssrMetaHandler) noteSummary(note *model.Note) string {
	return notesummary.Get(h.summaryMap(note, true))
}

func (h *ssrMetaHandler) summaryMap(note *model.Note, hydrate bool) map[string]any {
	if note == nil {
		return nil
	}
	m := map[string]any{}
	if note.Visibility != model.NoteVisibilityPublic && note.Visibility != model.NoteVisibilityHome {
		// viewer なしでは読めない note (followers / specified)。upstream の
		// packed note と同じく isHidden として扱い、本文を出さない。home は
		// 未ログインでも読めるので、upstream と同じく本文を出す (#3848)。
		m["isHidden"] = true
		return m
	}
	if !hydrate && embedHiddenFromVisitor(note, h.noteCreatedAtMs(note), time.Now().UnixMilli()) {
		// 返信先・引用先は公開でも、作者の設定 (ログイン必須・期間で隠す) で
		// 未ログインには見せないことがある。upstream は pack の shouldHideNote で
		// (⛔) に落とすので、/embed/notes の notehide と同じ判定に揃える。
		m["isHidden"] = true
		return m
	}
	if note.CW != nil {
		m["cw"] = *note.CW
	}
	if note.Text != nil {
		m["text"] = *note.Text
	}
	if n := len(note.FileIDs); n > 0 {
		files := make([]any, n)
		m["files"] = files
	}
	if note.HasPoll {
		m["poll"] = map[string]any{}
	}
	if note.ReplyID != nil {
		m["replyId"] = *note.ReplyID
		if hydrate {
			if reply := h.noteByID(*note.ReplyID); reply != nil {
				m["reply"] = h.summaryMap(reply, false)
			}
		}
	}
	if note.RenoteID != nil {
		m["renoteId"] = *note.RenoteID
		if hydrate {
			if renote := h.noteByID(*note.RenoteID); renote != nil {
				m["renote"] = h.summaryMap(renote, false)
			}
		}
	}
	return m
}

// embedHiddenFromVisitor reports whether an embedded reply / renote must be
// summarized as hidden for an anonymous visitor, using the same decision as
// the REST embed gate (notehide.Hider.HideEmbeds with viewer=nil).
//
// 作者の行が読めない (User が nil) ときは、設定を確かめられないので隠す。
// REST の embed gate は設定が不明なら作者の設定を見ないが、SSR はクローラに
// 渡る経路なので fail closed にする。
func embedHiddenFromVisitor(note *model.Note, createdAtMs, nowMs int64) bool {
	// 退会したローカルの利用者のノートは、引用・返信の要約にも出さない (#4385)。
	if note.User == nil || notesfilter.IsDeletedLocalAuthor(note.User) {
		return true
	}
	return corenote.HideEmbedDecision(nil, corenote.FactsFromModel(note, createdAtMs), nil, nowMs)
}

// noteByID fetches a reply / renote target with its author preloaded, so that
// embedHiddenFromVisitor can read the author's preferences.
func (h *ssrMetaHandler) noteByID(id string) *model.Note {
	if h.noteRepo == nil || id == "" {
		return nil
	}
	n, err := h.noteRepo.FindByIDWithUser(id)
	if err != nil {
		return nil
	}
	return n
}

// noteMediaOG builds the media half of upstream note.tsx's ogBlock: video meta
// for every attached video, then either the images (summary_large_image) or the
// author's avatar (summary).
//
// sensitive なファイルを除外しないのは upstream と同じ (note.tsx は
// isSensitive を見ない。gallery-post.tsx だけが見る)。
func noteMediaOG(files []entity.DriveFileEntity, avatarURL string) string {
	var sb strings.Builder
	var images []entity.DriveFileEntity
	for _, f := range files {
		switch {
		case strings.HasPrefix(f.Type, "video/"):
			sb.WriteString(propertyTag("og:video:url", f.URL))
			sb.WriteString(propertyTag("og:video:secure_url", f.URL))
			sb.WriteString(propertyTag("og:video:type", f.Type))
			if f.ThumbnailURL != nil && *f.ThumbnailURL != "" {
				sb.WriteString(propertyTag("og:video:image", *f.ThumbnailURL))
			}
			if f.Properties.Width != nil {
				sb.WriteString(propertyTag("og:video:width", strconv.Itoa(*f.Properties.Width)))
			}
			if f.Properties.Height != nil {
				sb.WriteString(propertyTag("og:video:height", strconv.Itoa(*f.Properties.Height)))
			}
		case strings.HasPrefix(f.Type, "image/"):
			images = append(images, f)
		}
	}
	if len(images) > 0 {
		sb.WriteString(metaTag("twitter:card", "summary_large_image"))
		for _, f := range images {
			sb.WriteString(propertyTag("og:image", f.URL))
			if f.Properties.Width != nil {
				sb.WriteString(propertyTag("og:image:width", strconv.Itoa(*f.Properties.Width)))
			}
			if f.Properties.Height != nil {
				sb.WriteString(propertyTag("og:image:height", strconv.Itoa(*f.Properties.Height)))
			}
		}
		return sb.String()
	}
	sb.WriteString(metaTag("twitter:card", "summary"))
	if avatarURL != "" {
		sb.WriteString(propertyTag("og:image", avatarURL))
	}
	return sb.String()
}

// authorImageOG is the avatar-backed og:image + twitter:card pair that upstream
// clip / flash / page / gallery emit when they have no better image.
// avatarUrl が無いときは card ごと出さない (upstream の三項分岐と同じ)。
func authorImageOG(avatarURL string) string {
	if avatarURL == "" {
		return ""
	}
	return propertyTag("og:image", avatarURL) + metaTag("twitter:card", "summary")
}

// largeImageOG is the summary_large_image variant used when the page has a
// representative image of its own (gallery の 1 枚目、page の eyeCatchingImage)。
func largeImageOG(f *entity.DriveFileEntity) string {
	if f == nil {
		return ""
	}
	url := f.URL
	if f.ThumbnailURL != nil && *f.ThumbnailURL != "" {
		url = *f.ThumbnailURL
	}
	if url == "" {
		return ""
	}
	return propertyTag("og:image", url) + metaTag("twitter:card", "summary_large_image")
}

// strOrEmpty dereferences an optional string into the non-nil form upstream
// passes as `desc` (`?? ”`). description タグ自体は必ず出る。
func strOrEmpty(p *string) *string {
	if p == nil {
		empty := ""
		return &empty
	}
	v := *p
	return &v
}

// fileByID packs a single drive file (page の eyeCatchingImage 用)。
func (h *ssrMetaHandler) fileByID(id *string) *entity.DriveFileEntity {
	if id == nil || *id == "" {
		return nil
	}
	files := h.filesOf([]string{*id})
	if len(files) == 0 {
		return nil
	}
	return &files[0]
}

// displayName returns the OGP title fragment for a user (`Name (@handle)`).
func displayName(u *model.User) string {
	handle := "@" + u.Username
	if u.Host != nil && *u.Host != "" {
		handle += "@" + *u.Host
	}
	if u.Name != nil && *u.Name != "" {
		return *u.Name + " (" + handle + ")"
	}
	return handle
}

// lookupUserByAcct resolves `alice` / `alice@remote.example` to a user row. It
// returns nil when there is no such user, and failed when the read failed.
func (h *ssrMetaHandler) lookupUserByAcct(acct string) (u *model.User, failed bool) {
	if h.userRepo == nil || acct == "" {
		return nil, false
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(acct, "@"), "@")
	if name == "" {
		return nil, false
	}
	u, err := h.userRepo.FindByUsernameLower(strings.ToLower(name), h.acctHost(acct))
	if err != nil {
		return nil, ssrReadFailed("user", err)
	}
	return u, false
}

// acctHost returns the host part of an acct, or nil when it names a local user.
// 自ホスト宛ての acct は local 扱いにする (upstream の Acct.parse と同じ)。
//
// **DB に行が無くても判定できるのが要点 (#3030)。** acct 文字列だけで
// 「よそのインスタンスの誰か」と分かるので、まだ解決していないリモート
// ユーザーでも noindex を落とさずに済む。`ugcVisibilityForVisitor` が `all` の
// 構成では、SPA が初回アクセスでリモートを解決してプロフィールを描くため、
// ここを素通しにすると**初回のクロールだけ index される**窓ができる。
func (h *ssrMetaHandler) acctHost(acct string) *string {
	_, host, _ := strings.Cut(strings.TrimPrefix(acct, "@"), "@")
	if host == "" || strings.EqualFold(host, h.cfg.Host) {
		return nil
	}
	return &host
}

// UserPage serves `/@:acct` and its sub paths (`/@:acct/notes` 等)。
func (h *ssrMetaHandler) UserPage(c *echo.Context) error {
	u, failed := h.lookupUserByAcct(c.Param("acct"))
	if failed {
		return h.renderUnavailable(c)
	}
	if u == nil {
		return h.renderBareShell(c, remoteHost(h.acctHost(c.Param("acct"))))
	}
	// 凍結ユーザーは upstream の検索条件 (isSuspended: false) で対象外。
	// 未ログイン訪問者への UGC 露出も meta の生成前に判定する (#2533)。
	// 退会したローカルの利用者も凍結と同じに扱う (#4385)。
	if u.HiddenFromNonModerators() || !h.visibleToVisitor(u.Host) {
		return h.renderBareShell(c, remoteHost(u.Host))
	}
	p := h.profileOf(u.ID)
	og := propertyTag("og:type", "blog") +
		propertyTag("og:title", displayName(u))
	// upstream は description が null ならタグごと出さない (空文字は出す)。
	if p != nil && p.Description != nil {
		og += propertyTag("og:description", *p.Description)
	}
	og += propertyTag("og:url", h.cfg.URL+"/@"+u.Username)
	og += authorImageOG(h.avatarURL(u))
	head := userHead(u, p, false) +
		h.userAlternateLinks(u, p, c.Param("sub") != "") +
		meLinks(p)
	// upstream の Layout title は og:title と違って host を付けない。
	name := u.Username
	if u.Name != nil && *u.Name != "" {
		name = *u.Name
	}
	var desc *string
	if p != nil {
		desc = strOrEmpty(p.Description)
	} else {
		desc = strOrEmpty(nil)
	}
	return h.render(c, shellOverrides{
		Head:         head,
		OG:           og,
		Title:        h.pageTitle(name + " (@" + u.Username + ")"),
		Description:  desc,
		CacheControl: ssrPermalinkCacheControl,
		RobotsTag:    robotsTagsFor(p),
		ClientCtx:    h.userClientCtx(c.Request().Context(), u),
	})
}

// UserPagePage serves `/@:acct/pages/:page`.
func (h *ssrMetaHandler) UserPagePage(c *echo.Context) error {
	u, failed := h.lookupUserByAcct(c.Param("acct"))
	if failed {
		return h.renderUnavailable(c)
	}
	if u == nil {
		return h.renderBareShell(c, remoteHost(h.acctHost(c.Param("acct"))))
	}
	if u.HiddenFromNonModerators() || !h.visibleToVisitor(u.Host) || h.pageRepo == nil {
		return h.renderBareShell(c, remoteHost(u.Host))
	}
	p := h.profileOf(u.ID)
	page, err := h.pageRepo.FindByUserAndName(u.ID, c.Param("page"))
	if ssrReadFailed("page", err) {
		return h.renderUnavailable(c)
	}
	// private の Page は作者にしか見せない (#3479)。HTML は閲覧者を区別せずに
	// 返すので、作者以外に題名・要約・ID を出さないよう「無い」ときと同じ応答に
	// する (Cache-Control も同じにしないと、ヘッダーで存在が分かる)。作者は
	// SPA が pages/show で本文を引くので困らない。本家は private を持たない。
	if err != nil || page == nil || page.Visibility != model.PageVisibilityPublic {
		return h.render(c, shellOverrides{Head: userHead(u, p, false)})
	}
	og := propertyTag("og:type", "article") +
		propertyTag("og:title", page.Title)
	if page.Summary != nil {
		og += propertyTag("og:description", *page.Summary)
	}
	// upstream page.tsx は permalink を /pages/<id> で広告する (SPA が解決する)。
	og += propertyTag("og:url", h.cfg.URL+"/pages/"+page.ID)
	if img := largeImageOG(h.fileByID(page.EyeCatchingImageID)); img != "" {
		og += img
	} else {
		og += authorImageOG(h.avatarURL(u))
	}
	return h.render(c, shellOverrides{
		Head:         userHead(u, p, false) + metaTag("misskey:page-id", page.ID),
		OG:           og,
		Title:        h.pageTitle(page.Title),
		Description:  strOrEmpty(page.Summary),
		CacheControl: ssrPermalinkCacheControl,
		RobotsTag:    robotsTagsFor(p),
	})
}

// NotePage serves `/notes/:id` for HTML clients. AP クライアント (Accept:
// application/activity+json) は先に AP handler が処理するので、ここには
// 来ない。
func (h *ssrMetaHandler) NotePage(c *echo.Context) error {
	if h.noteRepo == nil {
		return h.renderPlain(c)
	}
	primary, ok := h.noteRepo.(repository.NotePrimaryReader)
	if !ok {
		return h.renderPlain(c)
	}
	note, err := primary.FindByIDWithUserOnPrimary(c.Param("id"))
	if ssrReadFailed("note", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || note == nil {
		return h.renderPlain(c)
	}
	// visibility が public / home 以外 (followers / specified) の note は meta を
	// 出さない。クローラやリンク展開に、未ログインでは読めない投稿の本文・著者を
	// 渡さないため。upstream も /notes/:id を visibility In(['public', 'home'])
	// で引く (ClientServerService)。以前はピン留めしていない home を出して
	// いなかったので、home のノートのリンクがサーバー全体の meta だけのカードに
	// なっていた (#3848)。
	pinned := h.noteIsCurrentlyPinned(note)
	if note.Visibility != model.NoteVisibilityPublic && note.Visibility != model.NoteVisibilityHome {
		return h.renderBareShell(c, noteIsRemote(note))
	}
	// 投稿者が「ログインしないと見せない」設定なら meta も出さない。
	// upstream note ハンドラの `!note.user.requireSigninToViewContents` (#2533)。
	// 作者の行が読めないときは設定を確かめられないので、返信先・引用先と同じく
	// 出さない側に倒す。
	if note.User == nil {
		return h.renderBareShell(c, noteIsRemote(note))
	}
	// 退会したローカルの利用者のノートは、無いノートと同じく meta を出さない
	// (#4385)。行もノートも残るので、ここで止めないと名前・本文・添付が
	// 他のサーバーのリンクカードに載る。
	if notesfilter.IsDeletedLocalAuthor(note.User) {
		return h.renderBareShell(c, false)
	}
	if !corenote.AnonymousPublicationAllowed(corenote.FactsFromModel(note, h.noteCreatedAtMs(note)), pinned, time.Now().UnixMilli()) {
		return h.renderBareShell(c, noteIsRemote(note))
	}
	if !h.visibleToVisitor(note.UserHost) {
		return h.renderBareShell(c, noteIsRemote(note))
	}
	// プラグインが配送先を絞ったノートは meta を出さない (#4199)。外したサーバーが
	// リンクカードを作るために /notes/:id を取ると、署名も User-Agent も無しに
	// 要約と添付を読めてしまう。条件を読めないとき (DenyAll) も出さない。
	//
	// **条件に自分のホストを入れても、OGP は出さないままにする (#4203)。** 埋め込み・
	// フィード・未ログインの notes/show は自分のホストとして判定するが、OGP を取りに
	// 来るのは主にリンクカードを作る他のサーバーで、どのサーバーかを確かめられない。
	if note.UserHost == nil && h.noteDelivery.Rule(c.Request().Context(), note.ID).Restricted() {
		return h.renderBareShell(c, false)
	}
	title := ""
	if note.User != nil {
		title = displayName(note.User)
	}
	summary := h.noteSummary(note)
	og := propertyTag("og:type", "article")
	if title != "" {
		og += propertyTag("og:title", title)
	}
	// upstream は本文そのままではなく getNoteSummary を使う。添付数・投票・
	// 返信元が要約に含まれるので、リンク展開だけ見ても中身が分かる。
	og += propertyTag("og:description", summary)
	og += propertyTag("og:url", h.cfg.URL+"/notes/"+note.ID)
	og += noteMediaOG(h.filesOf(note.FileIDs), h.avatarURL(note.User))
	var profile *model.UserProfile
	if note.User != nil {
		profile = h.profileOf(note.User.ID)
	}
	// upstream note.tsx は isRenotePacked (= renoteId != null) で noindex。
	// 引用リノートも対象で、他人の投稿を写した URL を検索対象にしない。
	// リモート判定は bail-out 側と同じ `noteIsRemote` に揃える (#3030)。
	// `userHead` が見る `note.User.Host` だけだと、`User` が nil のときに
	// remote の noindex が落ちる。
	head := userHead(note.User, profile, note.RenoteID != nil || noteIsRemote(note)) +
		metaTag("misskey:note-id", note.ID) +
		h.noteAlternateLinks(note)
	return h.render(c, shellOverrides{
		Head:         head,
		OG:           og,
		Title:        h.pageTitle(title),
		Description:  &summary,
		CacheControl: ssrPermalinkCacheControl,
		RobotsTag:    robotsTagsFor(profile),
		ClientCtx:    h.noteClientCtx(c.Request().Context(), note.ID),
	})
}

func (h *ssrMetaHandler) noteIsCurrentlyPinned(n *model.Note) bool {
	if h.piningRepo == nil || n == nil {
		return false
	}
	p, err := h.piningRepo.FindByPair(n.UserID, n.ID)
	return err == nil && p != nil
}

func (h *ssrMetaHandler) noteCreatedAtMs(n *model.Note) int64 {
	if n == nil || h.idGen == nil {
		return 0
	}
	t, err := h.idGen.ParseTime(n.ID)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// ClipPage serves `/clips/:clip`.
func (h *ssrMetaHandler) ClipPage(c *echo.Context) error {
	if h.clipRepo == nil {
		return h.renderPlain(c)
	}
	clip, err := h.clipRepo.FindByID(c.Param("clip"))
	if ssrReadFailed("clip", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || clip == nil || !clip.IsPublic {
		return h.renderPlain(c)
	}
	author, failed := h.userByID(clip.UserID)
	if failed {
		return h.renderUnavailable(c)
	}
	og := propertyTag("og:type", "article") +
		propertyTag("og:title", clip.Name)
	if clip.Description != nil {
		og += propertyTag("og:description", *clip.Description)
	}
	og += propertyTag("og:url", h.cfg.URL+"/clips/"+clip.ID)
	og += authorImageOG(h.avatarURL(author))
	profile := h.profileOf(clip.UserID)
	return h.render(c, shellOverrides{
		Head:         userHead(author, profile, false) + metaTag("misskey:clip-id", clip.ID),
		OG:           og,
		Title:        h.pageTitle(clip.Name),
		Description:  strOrEmpty(clip.Description),
		CacheControl: ssrPermalinkCacheControl,
		RobotsTag:    robotsTagsFor(profile),
		ClientCtx:    h.clipClientCtx(clip.ID),
	})
}

// FlashPage serves `/play/:id`.
func (h *ssrMetaHandler) FlashPage(c *echo.Context) error {
	if h.flashRepo == nil {
		return h.renderPlain(c)
	}
	flash, err := h.flashRepo.FindByID(c.Param("id"))
	if ssrReadFailed("flash", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || flash == nil {
		return h.renderPlain(c)
	}
	// 非公開の Flash は API (flash/show) では所有者以外に存在しない扱いにして
	// いるので、ここでも title / summary / 作者を出さない。SSR はセッションを
	// 見ない (Cookie 認証を持たない) ので所有者かどうかを判定できず、非公開は
	// 一律に素の shell を返す。upstream はここで可視性を見ない (divergence.md)。
	if flash.Visibility != "" && flash.Visibility != "public" {
		return h.renderPlain(c)
	}
	author, failed := h.userByID(flash.UserID)
	if failed {
		return h.renderUnavailable(c)
	}
	og := propertyTag("og:type", "article") +
		propertyTag("og:title", flash.Title) +
		propertyTag("og:description", flash.Summary) +
		propertyTag("og:url", h.cfg.URL+"/play/"+flash.ID) +
		authorImageOG(h.avatarURL(author))
	profile := h.profileOf(flash.UserID)
	return h.render(c, shellOverrides{
		Head:         userHead(author, profile, false) + metaTag("misskey:flash-id", flash.ID),
		OG:           og,
		Title:        h.pageTitle(flash.Title),
		Description:  &flash.Summary,
		CacheControl: ssrPermalinkCacheControl,
		RobotsTag:    robotsTagsFor(profile),
	})
}

// GalleryPage serves `/gallery/:post`.
func (h *ssrMetaHandler) GalleryPage(c *echo.Context) error {
	if h.galleryRepo == nil {
		return h.renderPlain(c)
	}
	posts, err := h.galleryRepo.FindPostsByIDs([]string{c.Param("post")})
	if ssrReadFailed("gallery post", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || len(posts) == 0 {
		return h.renderPlain(c)
	}
	post := posts[0]
	author := post.User
	if author == nil {
		var failed bool
		if author, failed = h.userByID(post.UserID); failed {
			return h.renderUnavailable(c)
		}
	}
	// 退会したローカルの利用者の投稿は、gallery/posts/show と同じく無いものとして
	// 扱い、題名・説明・画像・作者を出さない (#4385)。
	if notesfilter.IsDeletedLocalAuthor(author) {
		return h.renderPlain(c)
	}
	og := propertyTag("og:type", "article") +
		propertyTag("og:title", post.Title)
	if post.Description != nil {
		og += propertyTag("og:description", *post.Description)
	}
	og += propertyTag("og:url", h.cfg.URL+"/gallery/"+post.ID)
	// sensitive な投稿は作品そのものを展開先に出さず、著者の avatar に落とす
	// (upstream gallery-post.tsx の分岐)。
	if post.IsSensitive {
		og += authorImageOG(h.avatarURL(author))
	} else {
		files := h.filesOf(post.FileIDs)
		if len(files) > 0 {
			og += largeImageOG(&files[0])
		}
	}
	profile := h.profileOf(post.UserID)
	head := userHead(author, profile, false) +
		metaTag("misskey:gallery-post-id", post.ID)
	return h.render(c, shellOverrides{
		Head:         head,
		OG:           og,
		Title:        h.pageTitle(post.Title),
		Description:  strOrEmpty(post.Description),
		CacheControl: ssrPermalinkCacheControl,
		RobotsTag:    robotsTagsFor(profile),
	})
}

// NoIndexPage serves the shell with `noindex`, for pages that have no business
// being in search results. 中身は SPA が描くので shell のままでよく、出したい
// のは `<meta name="robots" content="noindex">` だけ。
//
// 現在の利用者:
//   - `/tags/:tag` / `/user-tags/:tag` — upstream も `{ noindex: true }` で描く。
//     タグの組み合わせは無限に増える
//   - `/instance-info/:host` — **upstream は SSR していない** (#3030)。自鯖の
//     情報ではないものを検索結果に出す意味が無く、連合先の数だけ URL が増える
func (h *ssrMetaHandler) NoIndexPage(c *echo.Context) error {
	return h.render(c, shellOverrides{NoIndex: true})
}

// ChannelPage serves `/channels/:channel` (upstream views/channel.tsx)。
func (h *ssrMetaHandler) ChannelPage(c *echo.Context) error {
	if h.channelRepo == nil {
		return h.renderPlain(c)
	}
	ch, err := h.channelRepo.FindByID(c.Param("channel"))
	if ssrReadFailed("channel", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || ch == nil {
		return h.renderPlain(c)
	}
	og := propertyTag("og:type", "website") +
		propertyTag("og:title", ch.Name)
	if ch.Description != nil {
		og += propertyTag("og:description", *ch.Description)
	}
	og += propertyTag("og:url", h.cfg.URL+"/channels/"+ch.ID)
	// banner はチャンネルの顔なので、あればそれを展開先に出す。
	if banner := h.fileByID(ch.BannerID); banner != nil && banner.URL != "" {
		og += propertyTag("og:image", banner.URL) + metaTag("twitter:card", "summary")
	}
	return h.render(c, shellOverrides{
		OG:           og,
		Title:        h.pageTitle(ch.Name),
		Description:  strOrEmpty(ch.Description),
		CacheControl: ssrPermalinkCacheControl,
	})
}

// ReversiGamePage serves `/reversi/g/:game` (upstream views/reversi-game.tsx)。
func (h *ssrMetaHandler) ReversiGamePage(c *echo.Context) error {
	if h.reversiRepo == nil {
		return h.renderPlain(c)
	}
	game, err := h.reversiRepo.FindByID(c.Param("game"))
	if ssrReadFailed("reversi game", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || game == nil {
		return h.renderPlain(c)
	}
	title, failed := h.reversiTitle(game)
	if failed {
		return h.renderUnavailable(c)
	}
	// upstream は固定文言。対局内容は出さない。
	const description = "⚫⚪Misskey Reversi⚪⚫"
	og := propertyTag("og:type", "article") +
		propertyTag("og:title", title) +
		propertyTag("og:description", description) +
		propertyTag("og:url", h.cfg.URL+"/reversi/g/"+game.ID) +
		metaTag("twitter:card", "summary")
	desc := description
	return h.render(c, shellOverrides{
		OG:           og,
		Title:        h.pageTitle(title),
		Description:  &desc,
		CacheControl: ssrArchiveCacheControl,
	})
}

// reversiTitle mirrors upstream の `${user1.username} vs ${user2.username}`.
// 対局者の行が無くても落とさず、空の側は空文字のままにする。failed reports that a
// player's row could not be read.
func (h *ssrMetaHandler) reversiTitle(game *model.ReversiGame) (title string, failed bool) {
	name := func(embedded *model.User, id string) string {
		if embedded != nil {
			return embedded.Username
		}
		u, readFailed := h.userByID(id)
		failed = failed || readFailed
		if u == nil {
			return ""
		}
		return u.Username
	}
	title = name(game.User1, game.User1ID) + " vs " + name(game.User2, game.User2ID)
	return title, failed
}

// AnnouncementPage serves `/announcements/:id` (upstream views/announcement.tsx)。
func (h *ssrMetaHandler) AnnouncementPage(c *echo.Context) error {
	if h.announceRepo == nil {
		return h.renderPlain(c)
	}
	a, err := h.announceRepo.FindByID(c.Param("id"))
	if ssrReadFailed("announcement", err) {
		return h.renderUnavailable(c)
	}
	if err != nil || a == nil {
		return h.renderPlain(c)
	}
	// 個人宛てのお知らせ (userId が入っているもの) は permalink で配らない。
	// upstream も `userId: IsNull()` で絞っている。ここが緩むと、URL を
	// 知っているだけで他人宛ての通知内容が読める。
	if a.UserID != nil && *a.UserID != "" {
		return h.renderPlain(c)
	}
	description := announcementSummary(a.Text)
	og := propertyTag("og:type", "article") +
		propertyTag("og:title", a.Title) +
		propertyTag("og:description", description) +
		propertyTag("og:url", h.cfg.URL+"/announcements/"+a.ID)
	if a.ImageURL != nil && *a.ImageURL != "" {
		og += propertyTag("og:image", h.absoluteURL(*a.ImageURL)) +
			metaTag("twitter:card", "summary_large_image")
	}
	return h.render(c, shellOverrides{
		OG:           og,
		Title:        h.pageTitle(a.Title),
		Description:  &description,
		CacheControl: ssrArchiveCacheControl,
	})
}

// announcementSummary truncates the body like upstream announcement.tsx
// (100 文字を超えたら "…" を付ける)。**rune 単位で数える**: byte で切ると
// 日本語の途中で切れて壊れた UTF-8 が meta に載る。
func announcementSummary(text string) string {
	const limit = 100
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// userByID reads a user row. It returns nil when there is no such user, and
// failed when the read failed.
func (h *ssrMetaHandler) userByID(id string) (u *model.User, failed bool) {
	if h.userRepo == nil || id == "" {
		return nil, false
	}
	u, err := h.userRepo.FindByID(id)
	if err != nil {
		return nil, ssrReadFailed("user", err)
	}
	return u, false
}

// prefersHTML reports whether the client asked for HTML rather than
// ActivityPub JSON. `/@:acct` と `/notes/:id` は AP actor / object の URL でも
// あるので、Accept を見て振り分ける。
func prefersHTML(c *echo.Context) bool {
	accept := c.Request().Header.Get(echo.HeaderAccept)
	if accept == "" {
		return true
	}
	return !strings.Contains(accept, "application/activity+json") &&
		!strings.Contains(accept, "application/ld+json")
}
