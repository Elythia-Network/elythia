// Package ap provides ActivityPub resource endpoints for users and notes.
package ap

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/notehide"
	"github.com/elythia-network/elythia/internal/api/userrelation"
	"github.com/elythia-network/elythia/internal/core/avatardecoration"
	corefederation "github.com/elythia-network/elythia/internal/core/federation"
	corelocalfederation "github.com/elythia-network/elythia/internal/core/localfederation"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	coreuser "github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/core/userpack"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
	"github.com/elythia-network/elythia/internal/misc/vary"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// RemoteFetcher fetches remote ActivityPub objects.
type RemoteFetcher interface {
	FetchObject(uri string) ([]byte, error)
}

// RemoteResolver resolves remote actors and notes.
type RemoteResolver interface {
	ResolveActor(uri string) (*model.User, error)
	ResolveNote(uri string) (*model.Note, error)
	// *AllowCrossHost variants relax the request-url ↔ id host binding for
	// user-initiated /api/ap/show lookups (upstream CrossOrigin softfail、#1828)。
	// federation-loop の解決は Strict な ResolveActor / ResolveNote を使う。
	ResolveActorAllowCrossHost(uri string) (*model.User, error)
	ResolveNoteAllowCrossHost(uri string) (*model.Note, error)
}

// HostBlockChecker reports whether a remote host is blocked / federation-allowed
// under the running instance's federation policy (none / specified / blockedHosts)。
// APIShow uses it to reject lookups of non-federated hosts (#1557、upstream
// UtilityService.isFederationAllowedUri)。
type HostBlockChecker interface {
	IsBlocked(host string) bool
	IsAllowed(host string) bool
	// FederationDisabled reports whether the instance federation mode is
	// "none" (fully isolated)。true のとき AP serve handler は 403 を返す
	// (upstream ActivityPubServerService の federation==='none' gate、#1879)。
	FederationDisabled() bool
}

// Handler handles ActivityPub resource endpoints.
type Handler struct {
	// decorationSource は `_cheripia_decorations` の collection の中身を作る (#4262)。
	decorationSource DecorationSource
	// detailExtras は UserDetailed のピン留め・移行先を users/show と同じ規則で埋める (#3330)。
	detailExtras     userpack.DetailExtras
	renderer         *activitypub.Renderer
	userService      *coreuser.Service
	queryService     *corenote.QueryService
	keypairRepo      repository.UserKeypairRepository
	keypairExtraRepo repository.UserKeypairExtraRepository
	idGen            id.Generator
	remoteFetcher    RemoteFetcher
	remoteResolver   RemoteResolver
	nonAPFallback    echo.HandlerFunc
	// hostBlocker / localHost は APIShow の federation-allow gate (#1557) に使う。
	// localHost は自インスタンスの hostname (gate を skip する判定用)。未配線
	// (nil) なら gate 無効 = 全 host 許可 (legacy 挙動)。
	hostBlocker HostBlockChecker
	localHost   string
	// allowExternalRedirect は meta.allowExternalApRedirect を返す (未配線なら許す)。
	allowExternalRedirect func() bool
	// selfOrigin は config.url。外部への転送かどうかを scheme とポートまで見て決める。
	// ap/show・ap/get が URI を自分のものとみなすかもポート込みのホストで決める。
	selfOrigin *url.URL
	// softwareBlocker は受信を拒否するソフトウェア (meta.inboxSuspendedSoftware) の
	// 判定。ドメインブロックと同じく FEDERATION_NOT_ALLOWED にする (#3563)。resolver
	// も取り込みを拒むが、ここで止めないと取得した生の AP JSON をそのまま返す。
	softwareBlocker         SoftwareSuspensionChecker
	localFederationObserver activitypub.LocalFederationObserver
	// backfillGroup collapses parallel lazy-backfill 経路の Generate +
	// InsertIfAbsent を同 user ID で 1 回に集約する。多 goroutine が
	// 同時に backfill しても entropy / CPU を浪費しない (#1081 review #1)。
	backfillGroup singleflight.Group
	// relation は ap/show が返す UserDetailedNotMe に viewer→target の relation
	// block (isFollowing 等) を埋めるための repo 束 (#1778)。未配線なら relation は
	// omit (= legacy 挙動)。
	relation userrelation.Repos
	// followingRepo は followers/following collection endpoint (#1877) の page
	// 取得用。未配線なら両 endpoint は 404 (= legacy 挙動)。
	followingRepo repository.FollowingRepository
	// noteRepo は outbox collection endpoint (#1878) の public note 取得 +
	// pure renote の target URI 解決用。未配線なら outbox は 404。
	noteRepo repository.NoteRepository
	// quoteAuthorizations は引用の承認の実体を配る (FEP-044f、#3234)。
	quoteAuthorizations QuoteAuthorizationStore
	// noteHider は閲覧者が見てはいけない投稿の中身を隠す (#3786)。未配線だと
	// 匿名の閲覧者への ugcVisibilityForVisitor が効かないので、NewHandler の
	// 必須の引数で受ける (#3817)。
	noteHider *notehide.Hider
	// entityPacker は利用者や投稿を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3790、#3792)。組み立てで渡す。
	entityPacker *entity.Packer
	// fetchSigner は /notes/:id と /notes/:id/activity の署名付き GET から、署名した
	// リモートの利用者を特定する (#3914)。未配線なら公開の投稿だけを返す (従来どおり)。
	fetchSigner FetchSignerAuthenticator
	// noteDelivery はプラグインが絞った照会先 (#4199)。nil なら絞らない。
	noteDelivery *notedelivery.Registry
	// fetchDelivery / fetchDeliverSoftware は、署名した人のホストへ配送するかの
	// 判定 (#3914)。配送しない相手には見せない投稿を返さない。
	fetchDelivery        DeliveryGate
	fetchDeliverSoftware SoftwareSuspensionChecker
	// moderatorChecker は ap/show が凍結・退会した利用者を見せてよい閲覧者か
	// (users/show と同じくモデレーターか) を決める。未配線なら誰にも見せない。
	moderatorChecker ModeratorChecker
}

// ModeratorChecker reports whether a user is a moderator. *role.Service
// satisfies it.
type ModeratorChecker interface {
	IsModerator(userID string) bool
}

// SetModeratorChecker wires the check ap/show uses to decide whether the
// viewer may see suspended and deleted local users, as users/show does.
func (h *Handler) SetModeratorChecker(m ModeratorChecker) {
	h.moderatorChecker = m
}

// SetLocalFederationObserver wires account-level availability and first-reference tracking.
func (h *Handler) SetLocalFederationObserver(observer activitypub.LocalFederationObserver) {
	h.localFederationObserver = observer
}

func (h *Handler) observeLocalUser(user *model.User, reason string) (bool, error) {
	if user == nil || !user.IsLocal() || h.localFederationObserver == nil {
		return true, nil
	}
	if !h.localFederationObserver.IsExternallyAvailable(user) {
		return false, nil
	}
	if user.FirstExternalReferenceAt != nil {
		return true, nil
	}
	_, err := h.localFederationObserver.ObserveExternalReference(user.ID, reason, "")
	if errors.Is(err, corelocalfederation.ErrFederationDisabled) {
		return false, nil
	}
	return err == nil, err
}

const apReferenceMemoContextKey = "apLocalReferenceMemo"

type apReferenceMemo struct {
	users         map[string]*model.User
	notes         map[string]*model.Note
	observedUsers map[string]bool
}

func (h *Handler) referenceMemo(c *echo.Context) *apReferenceMemo {
	if memo, ok := c.Get(apReferenceMemoContextKey).(*apReferenceMemo); ok {
		return memo
	}
	memo := &apReferenceMemo{
		users:         make(map[string]*model.User),
		notes:         make(map[string]*model.Note),
		observedUsers: make(map[string]bool),
	}
	c.Set(apReferenceMemoContextKey, memo)
	return memo
}

func (h *Handler) seedAPUser(c *echo.Context, user *model.User) {
	if user != nil {
		h.referenceMemo(c).users[user.ID] = user
	}
}

func (h *Handler) seedAPNote(c *echo.Context, note *model.Note) {
	if note != nil {
		h.referenceMemo(c).notes[note.ID] = note
	}
}

// lookupAPUser returns the user row for userID, reusing a row already read
// while serving this request. Repository errors are returned unchanged.
func (h *Handler) lookupAPUser(c *echo.Context, userID string) (*model.User, error) {
	memo := h.referenceMemo(c)
	if user := memo.users[userID]; user != nil {
		return user, nil
	}
	// 参照の確認が見るのは利用者の行だけなので、profile は引かない (#3989)。
	user, err := h.userService.FindByID(userID)
	if err != nil {
		return nil, err
	}
	if user != nil {
		memo.users[userID] = user
	}
	return user, nil
}

// resolveAPUser is lookupAPUser with a missing user reported as
// coreuser.ErrUserNotFound, like userService.ShowByID.
func (h *Handler) resolveAPUser(c *echo.Context, userID string) (*model.User, error) {
	user, err := h.lookupAPUser(c, userID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (ShowByID と同じ、#2799)。
		if repository.IsNotFound(err) {
			return nil, coreuser.ErrUserNotFound
		}
		return nil, err
	}
	return user, nil
}

// userLookupFailed answers a collection request whose owner lookup failed:
// 404 when the user does not exist, 500 otherwise.
func userLookupFailed(c *echo.Context, userID string, err error) error {
	if lookupMiss(err) {
		return c.NoContent(http.StatusNotFound)
	}
	// **DB 障害を not-found に丸めない** (#4517)。404 だと相手は「無い」として扱い、
	// コレクションを空として持ってしまう。
	slog.Error("ap: find collection owner", "userId", userID, "err", err)
	return c.NoContent(http.StatusInternalServerError)
}

// resolveAPAuthor returns the author of n for the reference check, reusing the
// author row the note query loaded with n.
func (h *Handler) resolveAPAuthor(c *echo.Context, n *model.Note) (*model.User, error) {
	// queryService.Show は投稿と同じ読み取りで作者の行も読んでいる (hydrateNoteRelations)。
	// 同じ要求の中なので、それを使い回して作者をもう一度引かない (#3989)。
	h.seedAPUser(c, n.User)
	return h.resolveAPUser(c, n.UserID)
}

// referenceRenderer returns the renderer for a response whose references are
// checked. Mentioned users are looked up through the request memo, so the
// check reuses the rows rendering read instead of reading them again (#3989).
//
// 渡すノートはこの要求の中で読んだものなので、一緒に読んだリノート先・返信先・
// 投票も引き直さない (#4585)。
func (h *Handler) referenceRenderer(c *echo.Context) *activitypub.Renderer {
	renderer := h.renderer.WithLoadedRelations()
	if h.localFederationObserver == nil {
		return renderer
	}
	return renderer.WithMentionUserLookup(func(userID string) (*model.User, error) {
		return h.lookupAPUser(c, userID)
	})
}

func (h *Handler) resolveAPNote(c *echo.Context, noteID string) (*model.Note, error) {
	memo := h.referenceMemo(c)
	if note := memo.notes[noteID]; note != nil {
		return note, nil
	}
	if h.noteRepo == nil {
		return nil, errors.New("ap: note repository is not wired")
	}
	note, err := h.noteRepo.FindByID(noteID)
	if err != nil {
		return nil, err
	}
	memo.notes[noteID] = note
	return note, nil
}

func (h *Handler) observeLocalUserOnce(c *echo.Context, user *model.User, reason string) (bool, error) {
	if user == nil || !user.IsLocal() || h.localFederationObserver == nil {
		return true, nil
	}
	memo := h.referenceMemo(c)
	h.seedAPUser(c, user)
	if memo.observedUsers[user.ID] {
		return true, nil
	}
	available, err := h.observeLocalUser(user, reason)
	if err == nil && available {
		memo.observedUsers[user.ID] = true
	}
	return available, err
}

func (h *Handler) requireAPUser(c *echo.Context, user *model.User, reason string) (bool, error) {
	available, err := h.observeLocalUserOnce(c, user, reason)
	if errors.Is(err, corelocalfederation.ErrFederationDisabled) || !available && err == nil {
		return false, nil
	}
	if err != nil {
		slog.Error("ap: local federation reference observation failed", "userId", user.ID, "reason", reason, "err", err)
		return false, err
	}
	return true, nil
}

// SetFollowingRepo wires the repository used by the followers/following AP
// collection endpoints (#1877)。
func (h *Handler) SetFollowingRepo(r repository.FollowingRepository) {
	h.followingRepo = r
}

// SetNoteRepo wires the repository used by the outbox AP collection endpoint
// (#1878)。
func (h *Handler) SetNoteRepo(r repository.NoteRepository) {
	h.noteRepo = r
}

// SetRelationRepos wires the repositories used to populate the viewer relation
// block on ap/show user responses (#1778)。
func (h *Handler) SetRelationRepos(r userrelation.Repos) {
	h.relation = r
}

// SetRemote attaches remote AP fetcher and resolver.
func (h *Handler) SetRemote(fetcher RemoteFetcher, resolver RemoteResolver) {
	h.remoteFetcher = fetcher
	h.remoteResolver = resolver
}

// SoftwareSuspensionChecker reports whether a host runs software listed in
// meta.inboxSuspendedSoftware (#3362)。実装は core/federation.NewInboxSuspendedChecker。
type SoftwareSuspensionChecker interface {
	IsSuspended(host string) bool
}

// federationDisabled reports whether the instance is fully isolated
// (federation mode "none")。AP serve handler はこのとき 403 を返す
// (#1879)。hostBlocker 未配線時は false (= serve、legacy 挙動)。
func (h *Handler) federationDisabled() bool {
	return h.hostBlocker != nil && h.hostBlocker.FederationDisabled()
}

// SetNonAPFallback registers a handler to serve when the incoming Accept
// header does not request an ActivityPub document. Typically the SPA HTML
// frontend is registered here so that browser reloads on actor/note URLs
// render the frontend instead of returning a bare 404 JSON. Echo does not
// re-dispatch errored handlers to the catch-all route, so this delegation
// has to happen inside the AP handler itself.
func (h *Handler) SetNonAPFallback(fn echo.HandlerFunc) {
	h.nonAPFallback = fn
}

// serveNonAP is called from AP resource handlers when the client did not
// request application/activity+json. When a fallback is wired (runtime)
// it renders the frontend HTML; otherwise (tests) it returns ErrNotFound
// so the behavior degrades gracefully when the handler is used in
// isolation.
func (h *Handler) serveNonAP(c *echo.Context) error {
	if h.nonAPFallback != nil {
		return h.nonAPFallback(c)
	}
	return echo.ErrNotFound
}

// NewHandler constructs a Handler.
//
// noteHider applies the per-viewer hideNote gate to the notes this handler
// packs (#3786) and entityPacker is the Packer it packs entities with (#3790).
// hostBlocker and localHost are the federation-policy checker and the local
// hostname APIShow uses to reject lookups of blocked / non-federated hosts
// (#1557). softwareBlocker is the meta.inboxSuspendedSoftware checker APIShow
// uses (#3563). detailExtras fills pinnedNotes / pinnedPage / movedTo /
// alsoKnownAs for ap/show (#3330).
func NewHandler(
	renderer *activitypub.Renderer,
	userService *coreuser.Service,
	queryService *corenote.QueryService,
	keypairRepo repository.UserKeypairRepository,
	idGen id.Generator,
	noteHider *notehide.Hider,
	entityPacker *entity.Packer,
	hostBlocker HostBlockChecker,
	localHost string,
	softwareBlocker SoftwareSuspensionChecker,
	detailExtras userpack.DetailExtras,
) *Handler {
	return &Handler{
		renderer:        renderer,
		userService:     userService,
		queryService:    queryService,
		keypairRepo:     keypairRepo,
		idGen:           idGen,
		noteHider:       noteHider,
		entityPacker:    entityPacker,
		hostBlocker:     hostBlocker,
		localHost:       localHost,
		softwareBlocker: softwareBlocker,
		detailExtras:    detailExtras,
	}
}

// SetKeypairExtraRepo wires the Ed25519 keypair repository so that actor JSON
// responses can include `assertionMethod[]` Multikey entries for users that
// own an Ed25519 keypair (#1067 / #1069). Optional: 未配線でも RSA only で
// 動き、upstream Misskey TS と同一の actor JSON shape を維持する。
func (h *Handler) SetKeypairExtraRepo(r repository.UserKeypairExtraRepository) {
	h.keypairExtraRepo = r
}

// lookupEd25519PublicKey returns the Ed25519 public key for the local user
// when keypairExtraRepo is wired. P1 マイグレーション前から存在する旧 user
// には user_keypair_extra に行が無いため、ErrRecordNotFound のときに lazy
// backfill (鍵生成 + InsertIfAbsent + 再 lookup) を行って actor JSON に
// assertionMethod を expose する (#1072)。生成失敗 / PEM parse 失敗のいずれも
// nil を返して RSA only にフォールバックする。
//
// 並列 actor JSON 生成で同 user に対して複数 goroutine が backfill を
// 開始しても、InsertIfAbsent (ON CONFLICT DO NOTHING) で 最初に書かれた
// 行が残り、後続は再 lookup で既存行を取得する → race-safe。
//
// DB error (= ErrRecordNotFound 以外) と PEM parse error は診断のため
// slog.Warn を出す。
func (h *Handler) lookupEd25519PublicKey(user *model.User) ed25519.PublicKey {
	if user == nil {
		return nil
	}
	userID := user.ID
	if h.keypairExtraRepo == nil {
		return nil
	}
	if h.localFederationObserver != nil && !h.localFederationObserver.IsExternallyAvailable(user) {
		return nil
	}
	row, err := h.keypairExtraRepo.FindByUserID(userID)
	if err == nil {
		return h.parseEd25519PublicKeyOrLog(userID, row.Ed25519PublicKey)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		slog.Warn("ed25519 keypair lookup failed",
			"userID", userID, "error", err)
		return nil
	}
	// 行なし → P5 lazy backfill 経路
	return h.backfillEd25519PublicKey(userID)
}

// backfillEd25519PublicKey generates a fresh Ed25519 keypair for a local user
// that pre-dates the P1 migration, persists it via InsertIfAbsent (race-safe),
// and returns the public key for the renderer. Any failure path returns nil
// → RSA only fallback。
//
// 同 userID への並行 backfill は singleflight で 1 回に集約され、Generate +
// InsertIfAbsent + 再 lookup を多 goroutine が個別に走らせる無駄を抑える
// (#1081 review #1)。InsertIfAbsent の戻り値 inserted で「自分が書いた」
// 「他が先に書いた」を区別し、inserted=true なら自身が生成した PEM を
// そのまま返して再 FindByUserID を skip (= 1 query 削減 #1081 review #2)。
func (h *Handler) backfillEd25519PublicKey(userID string) ed25519.PublicKey {
	val, _, _ := h.backfillGroup.Do(userID, func() (any, error) {
		// 失敗時に typed-nil の ed25519.PublicKey を返すと caller 側で
		// `val == nil` が false になる (interface comparison の罠)。明示的に
		// untyped nil を return して check が正しく short-circuit するように
		// する。
		if pub := h.runEd25519Backfill(userID); pub != nil {
			return pub, nil
		}
		return nil, nil
	})
	if val == nil {
		return nil
	}
	return val.(ed25519.PublicKey)
}

func (h *Handler) runEd25519Backfill(userID string) ed25519.PublicKey {
	privPEM, pubPEM, err := activitypub.GenerateEd25519Keypair()
	if err != nil {
		slog.Warn("ed25519 backfill keypair generate failed",
			"userID", userID, "error", err)
		return nil
	}
	inserted, err := h.keypairExtraRepo.InsertIfAbsent(&model.UserKeypairExtra{
		UserID:            userID,
		Ed25519PublicKey:  pubPEM,
		Ed25519PrivateKey: privPEM,
	})
	if err != nil {
		slog.Warn("ed25519 backfill insert failed",
			"userID", userID, "error", err)
		return nil
	}
	if inserted {
		// 自身が書いた行 → 生成済 PEM をそのまま返す (1 query 削減)
		return h.parseEd25519PublicKeyOrLog(userID, pubPEM)
	}
	// 並列 race (= singleflight 期間外の重複 backfill) で別 goroutine が
	// 先に書いた → 再 lookup で永続化された別公開鍵を取得
	row, err := h.keypairExtraRepo.FindByUserID(userID)
	if err != nil {
		slog.Warn("ed25519 backfill re-lookup failed",
			"userID", userID, "error", err)
		return nil
	}
	return h.parseEd25519PublicKeyOrLog(userID, row.Ed25519PublicKey)
}

// parseEd25519PublicKeyOrLog parses an Ed25519 PEM and logs on failure.
// Shared by lookup / backfill paths.
func (h *Handler) parseEd25519PublicKeyOrLog(userID, pemStr string) ed25519.PublicKey {
	pub, err := activitypub.ParseEd25519PublicKeyPEM(pemStr)
	if err != nil {
		slog.Warn("ed25519 PEM parse failed",
			"userID", userID, "error", err)
		return nil
	}
	return pub
}

// User handles GET /users/:id with ActivityPub content negotiation.
// AP clients (Accept: application/activity+json) receive the Person
// document; browser callers are 302-redirected to the canonical
// `/@<username>` permalink so the SPA's userPage route can resolve.
//
// Misskey TS の ClientServerService.ts と同じ挙動: 共有 frontend は
// `/users/:id` の SPA ルートを持たず `/@:acct` のみなので、QR code (frontend
// が自分の id で組み立てる) や AP federation 由来のリンクから来た訪問者を
// 確実に SPA で開けるよう backend で redirect する (#691)。リモート user
// の場合は SPA 側でも canonical な remote URI を開かせるため Host 付きで
// `/@username@host` 形式に redirect する。
func (h *Handler) User(c *echo.Context) error {
	// Vary: Accept は AP / browser の両分岐を持つすべての response に必要。
	// content-negotiation 実行前に header を立てておけば、redirect / Person /
	// 404 のいずれが返っても intermediate cache が誤配信しない (#691 review)。
	vary.Add(c.Response().Header(), "Accept")

	id := c.Param("id")
	bundle, err := h.userService.ShowByID(id)
	if err != nil {
		// 既存仕様: AP client は 404、browser も 404 (ID 不正)
		if lookupMiss(err) {
			return c.NoContent(http.StatusNotFound)
		}
		// **DB 障害を not-found に丸めない** (#4517)。404 は相手に「無い」と伝わる。
		slog.Error("ap: find user", "userId", id, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	if bundle.User.IsDeleted && bundle.User.IsLocal() {
		return c.NoContent(http.StatusNotFound)
	}

	if !wantsActivityJSON(c.Request().Header.Get("Accept")) {
		// suspended local user は upstream Misskey TS と同じく 404。SPA の
		// `/@<username>` route に流すと「アカウントが見つかりません」UI が
		// 出るが、upstream 仕様 (`isSuspended: false` filter) と合わせて
		// backend 側で明示的に止める (#691 review)。
		if (bundle.User.Host == nil || *bundle.User.Host == "") && bundle.User.IsSuspended {
			return c.NoContent(http.StatusNotFound)
		}
		// browser は username 付き permalink に redirect。
		acct := "/@" + bundle.User.Username
		if bundle.User.Host != nil && *bundle.User.Host != "" {
			acct += "@" + *bundle.User.Host
		}
		return c.Redirect(http.StatusFound, acct)
	}

	// federation 無効 (mode=none) なら actor を AP serve しない (#1879)。上の
	// browser (非AP Accept) 経路は redirect 済みなので、ローカル web UI は影響しない。
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}

	return h.apUserInfo(c, bundle)
}

// apUserInfo serves the AP branch shared by User (/users/:id) and UserByAcct
// (/@:acct)。upstream ActivityPubServerService.userInfo に相当する。
func (h *Handler) apUserInfo(c *echo.Context, bundle *coreuser.UserWithProfile) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	// suspended は upstream の route query (isSuspended: false) 相当で、
	// ローカル・リモートを問わず 404 (Person も redirect も返さない)。retention
	// した local deleted user も隠すが、remote deleted actor の redirect は維持する。
	if bundle.User.IsSuspended || (bundle.User.IsDeleted && bundle.User.IsLocal()) {
		return c.NoContent(http.StatusNotFound)
	}
	// リモート actor は原本 URI へリダイレクトする。無いと他サーバーがこの
	// インスタンスの URL 経由で第三サーバーの actor を解決できない (#2506、
	// note の #2505 と同じ故障モード)。**note は 302 だが user は 301**
	// (upstream の使い分けに合わせる)。
	if bundle.User.Host != nil {
		// uri が無い・host が自ホストを指すのはデータ異常。upstream と同じく
		// 500 にする (自ホスト照合の割り切りは Note と同じ)。
		if bundle.User.URI == nil || *bundle.User.URI == "" ||
			(h.localHost != "" && strings.EqualFold(*bundle.User.Host, h.localHost)) {
			return c.NoContent(http.StatusInternalServerError)
		}
		return h.redirectAP(c, http.StatusMovedPermanently, *bundle.User.URI)
	}
	available, err := h.requireAPUser(c, bundle.User, "actor")
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	if !available {
		return c.NoContent(http.StatusNotFound)
	}
	// **profile を読めなかったら Person を返さない** (#4519)。profile の無い Person を
	// 受け取った相手は、自己紹介や fields を空で上書きする。
	if bundle.ProfileErr != nil {
		slog.Error("ap: find profile for actor", "userId", bundle.User.ID, "err", bundle.ProfileErr)
		return c.NoContent(http.StatusInternalServerError)
	}
	keypair, err := h.keypairRepo.FindByUserID(bundle.User.ID)
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	actorUser, err := h.filterActorLocalReferences(c, bundle.User)
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	person := h.renderer.RenderPerson(actorUser, bundle.Profile, keypair.PublicKey, h.lookupEd25519PublicKey(bundle.User))
	return h.writeAPJSON(c, person)
}

func (h *Handler) filterActorLocalReferences(c *echo.Context, user *model.User) (*model.User, error) {
	return corefederation.FilterLocalActorReferences(user, h.renderer.URLs(), func(id string) (*model.User, error) {
		target, err := h.resolveAPUser(c, id)
		if errors.Is(err, coreuser.ErrUserNotFound) {
			return nil, nil
		}
		return target, err
	}, h.localFederationObserver, "actor", func(target *model.User, reason string) (bool, error) {
		return h.observeLocalUserOnce(c, target, reason)
	})
}

// UserByAcct handles GET /@:acct with ActivityPub content negotiation.
// When the Accept header prefers application/activity+json (which is how
// other AP implementations resolve actors that they discovered via
// WebFinger or a raw link), return the Person document. Otherwise
// delegate to the non-AP fallback so browser reloads render the SPA
// frontend instead of a bare 404.
func (h *Handler) UserByAcct(c *echo.Context) error {
	// Vary: Accept は AP / browser の両分岐を持つすべての response に必要
	// (User と同じ規約。upstream も /@:acct の先頭で立てる)。
	vary.Add(c.Response().Header(), "Accept")
	if !wantsActivityJSON(c.Request().Header.Get("Accept")) {
		return h.serveNonAP(c)
	}
	// federation 無効 (mode=none) なら actor を AP serve しない (#1879)。/@acct も
	// /users/:id と同じく upstream で gate されるため、こちらにも入れる。browser 経路は
	// 上で serveNonAP に流れるので影響しない。
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	// /@alice or /@alice@host 形式。**host 部を捨てない** (#2506) — upstream は
	// acct の host でリモート actor を照合し、userInfo が原本へ 301 する。
	// 捨てると /@alice@remote.example がローカルの alice の Person を返す
	// 取り違えになる (要求した URL と id の一致しない document を配る)。
	//
	// 解析は upstream の Acct.parse に合わせる: 先頭の @ を 1 枚剥がし、
	// 2 分割 (2 個目以降の @ は捨てる)。
	acct := strings.TrimPrefix(c.Param("acct"), "@")
	username := acct
	var host *string
	if idx := strings.Index(acct, "@"); idx >= 0 {
		username = acct[:idx]
		rest := acct[idx+1:]
		if j := strings.Index(rest, "@"); j >= 0 {
			rest = rest[:j]
		}
		// 自ホストはローカル扱いに正規化する (upstream の isSelfHost 相当)。
		if rest != "" && !(h.localHost != "" && strings.EqualFold(rest, h.localHost)) {
			host = &rest
		}
	}
	// **DB 照合のみ** (upstream と同じ)。ShowByUsername の remote fallback を
	// 使うと、認証不要の GET が WebFinger + actor fetch の outbound を外部から
	// 強制できる増幅面になる。
	bundle, err := h.userService.ShowByUsernameDB(username, host)
	if err != nil {
		if lookupMiss(err) {
			return c.NoContent(http.StatusNotFound)
		}
		// **DB 障害を not-found に丸めない** (#4517)。
		slog.Error("ap: find user by acct", "username", username, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	return h.apUserInfo(c, bundle)
}

// writeActivityJSON serializes v and writes it with the ActivityPub
// content type. Remote implementations (Misskey, Mastodon, ...) check
// Content-Type before treating a response as an AP document, so a plain
// application/json would cause them to reject it.
func writeActivityJSON(c *echo.Context, v any) error {
	return writeActivityJSONBytes(c, mustMarshal(v))
}

// writeActivityJSONBytes writes an already serialized ActivityPub document.
func writeActivityJSONBytes(c *echo.Context, data []byte) error {
	return c.Blob(http.StatusOK, `application/activity+json; charset=utf-8`, data)
}

type localAPReferences struct {
	users []string
	notes []string
}

// extractLocalAPReferences serializes the API object before delegating to the
// shared semantic ActivityPub reference extractor. Human-readable content is ignored.
func extractLocalAPReferences(v any, urls *activitypub.URLBuilder) (localAPReferences, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return localAPReferences{}, err
	}
	users, notes := activitypub.ExtractLocalAPReferences(urls.BaseURL(), data)
	return localAPReferences{users: users, notes: notes}, nil
}

func (h *Handler) validateAPReferences(c *echo.Context, v any) (bool, error) {
	if h.localFederationObserver == nil {
		return true, nil
	}
	refs, err := extractLocalAPReferences(v, h.renderer.URLs())
	if err != nil {
		return false, err
	}
	return h.validateLocalAPReferences(c, refs)
}

// validateAPReferenceData is validateAPReferences for a document that is
// already serialized. The caller checks that the observer is wired.
func (h *Handler) validateAPReferenceData(c *echo.Context, data []byte) (bool, error) {
	users, notes := activitypub.ExtractLocalAPReferences(h.renderer.URLs().BaseURL(), data)
	return h.validateLocalAPReferences(c, localAPReferences{users: users, notes: notes})
}

func (h *Handler) validateLocalAPReferences(c *echo.Context, refs localAPReferences) (bool, error) {
	users := make(map[string]*model.User, len(refs.users)+len(refs.notes))
	reasons := make(map[string]string, len(refs.users)+len(refs.notes))
	for _, userID := range refs.users {
		user, err := h.resolveAPUser(c, userID)
		if err != nil {
			if errors.Is(err, coreuser.ErrUserNotFound) {
				continue
			}
			return false, err
		}
		users[userID] = user
		reasons[userID] = "actor"
	}
	for _, noteID := range refs.notes {
		note, err := h.resolveAPNote(c, noteID)
		if err != nil {
			if repository.IsNotFound(err) {
				continue
			}
			return false, err
		}
		if note == nil {
			continue
		}
		if note.UserHost != nil || note.LocalOnly {
			return false, nil
		}
		user, err := h.resolveAPUser(c, note.UserID)
		if err != nil {
			if errors.Is(err, coreuser.ErrUserNotFound) {
				continue
			}
			return false, err
		}
		if _, ok := users[note.UserID]; !ok {
			users[note.UserID] = user
			reasons[note.UserID] = "note"
		}
	}
	userIDs := make([]string, 0, len(users))
	for userID := range users {
		userIDs = append(userIDs, userID)
	}
	sort.Strings(userIDs)
	// Resolve and preflight every reference before recording any new external
	// reference. A later known-off note must not lock an unrelated actor on.
	for _, userID := range userIDs {
		user := users[userID]
		if user == nil || !user.IsLocal() || !h.localFederationObserver.IsExternallyAvailable(user) {
			return false, nil
		}
	}
	for _, userID := range userIDs {
		available, err := h.observeLocalUserOnce(c, users[userID], reasons[userID])
		if err != nil || !available {
			return available, err
		}
	}
	return true, nil
}

func (h *Handler) writeAPJSON(c *echo.Context, v any) error {
	if h.localFederationObserver == nil {
		return writeActivityJSON(c, v)
	}
	// 参照の確認と応答に、同じ Marshal の結果を使う。以前は確認のためと応答のためで
	// 2 回 Marshal していた (#3989)。
	data, err := json.Marshal(v)
	if err != nil {
		slog.Error("ap: validate response references", "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	available, err := h.validateAPReferenceData(c, data)
	if err != nil {
		slog.Error("ap: validate response references", "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	if !available {
		return c.NoContent(http.StatusNotFound)
	}
	return writeActivityJSONBytes(c, data)
}

// wantsActivityJSON reports whether the caller prefers an AP document.
// Any occurrence of application/activity+json or application/ld+json in
// the Accept header is treated as a positive signal.
func wantsActivityJSON(accept string) bool {
	return strings.Contains(accept, "application/activity+json") ||
		strings.Contains(accept, "application/ld+json")
}

// APIGet handles POST /api/ap/get — Admin専用。URIからActivityPubオブジェクトを取得。
func (h *Handler) APIGet(c *echo.Context) error {
	var req struct {
		URI *string `json:"uri"`
	}
	// 空の uri は本家の paramDef を通り、本家では new URL が投げて 500 になる。
	// Elythia は他の解決できない URI と同じく NO_SUCH_OBJECT を返す (#3768)。
	if err := c.Bind(&req); err != nil || req.URI == nil {
		return apierr.JSONInvalidParam(c)
	}
	uri := *req.URI

	// ローカルURIからオブジェクトを解決
	obj, err := h.resolveLocal(uri)
	if err == nil {
		return c.JSON(http.StatusOK, obj)
	}
	// **DB 障害でリモートの取得に進まない** (#4517)。自分の URL を取りに行き、
	// NO_SUCH_OBJECT と答えることになる。
	if !lookupMiss(err) {
		slog.Error("ap/get: resolve local object", "err", err)
		return apierr.JSONInternalError(c)
	}

	// リモートフェッチ
	if h.remoteFetcher != nil {
		data, err := h.remoteFetcher.FetchObject(uri)
		if err == nil {
			var parsed map[string]any
			if json.Unmarshal(data, &parsed) == nil {
				return c.JSON(http.StatusOK, parsed)
			}
		}
	}

	return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_OBJECT", "No such object.", "dc94d745-1262-4e63-a17d-fecaa57efc82"))
}

// APIShow handles POST /api/ap/show — URIからUser/Noteを解決して返す。
func (h *Handler) APIShow(c *echo.Context) error {
	var req struct {
		URI *string `json:"uri"`
	}
	// 空の uri は本家の paramDef を通り、本家では new URL が投げて 500 になる。
	// Elythia は他の解析できない URI と同じく URI_INVALID を返す (#3768)。
	if err := c.Bind(&req); err != nil || req.URI == nil {
		return apierr.JSONInvalidParam(c)
	}
	uri := *req.URI

	// URI を解析して host を得る。http(s) でない / host 無しは URI_INVALID
	// (upstream uriInvalid 1a5eab56)。
	_, hostErr := apShowURIHost(uri)
	if hostErr != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("URI_INVALID", "URI is invalid.", "1a5eab56-e47b-48c2-8d5e-217b897d70db"))
	}
	// federation-allow gate (upstream isFederationAllowedUri、#1557)。自 host は
	// skip し、remote host が blocked / 非 federation、または受信を拒否する
	// ソフトウェア (Elythia 独自、#3563) なら FEDERATION_NOT_ALLOWED (974b799e) を
	// 返す。gate 未配線なら全許可 (legacy)。
	if h.federationDenied(uri) {
		return c.JSON(http.StatusBadRequest, apierr.Error("FEDERATION_NOT_ALLOWED", "Federation for this host is not allowed.", "974b799e-1a29-4889-b706-18d4dd93e266"))
	}

	// 自ホストの /notes/<id> なら、DB にあるノートを返す。
	//
	// **見られるかでは落とさない。** 本家と同じく、見られない人には packNoteForAPI が
	// 中身を隠した形で返す。以前は未ログインの人として引いていたので、フォロワー限定・
	// 指名のノートは、投稿した本人にも「無い」と答えていた。
	if noteID := h.localObjectID(uri, "notes"); noteID != "" {
		n, err := h.queryService.ShowUnfiltered(noteID)
		// **DB 障害で外への解決に進まない** (#4517)。自分の URL を取りに行き、
		// 「無い」と答えることになる。本家も DB の例外は 500 で返す。
		if err != nil && !lookupMiss(err) {
			slog.Error("ap/show: find local note", "noteId", noteID, "err", err)
			return apierr.JSONInternalError(c)
		}
		// 行が無ければここで終える。先へ進んでも、自分の URL を取りに行くだけになる。
		// 退会したローカルの利用者のノートは、users/show と同じくモデレーター
		// 以外には見つからない扱いにする (#3207 で行もノートも残る)。
		viewer := middleware.GetUser(c)
		if err != nil || (notesfilter.IsDeletedLocalAuthor(n.User) && !h.viewerIsModerator(viewer)) {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_OBJECT", "No such object.", "dc94d745-1262-4e63-a17d-fecaa57efc82"))
		}
		return c.JSON(http.StatusOK, map[string]any{
			"type":   "Note",
			"object": h.packNoteForAPI(viewer, n),
		})
	}

	// 自ホストの /users/<id> ならローカルの利用者を返す
	if userID := h.localObjectID(uri, "users"); userID != "" {
		bundle, err := h.userService.ShowByID(userID)
		if err != nil && !lookupMiss(err) {
			slog.Error("ap/show: find local user", "userId", userID, "err", err)
			return apierr.JSONInternalError(c)
		}
		if err == nil && bundle.User.Host == nil {
			// **凍結・退会した利用者は、users/show と同じくモデレーター以外には
			// 見つからない扱いにする。** 退会しても行を残す設定 (#3207) では、
			// ここを通すと名前や自己紹介が期限なく読める。先へ進めるとリモートの
			// 解決で自分の URL を取りに行くだけなので、ここで NO_SUCH_OBJECT にする。
			viewer := middleware.GetUser(c)
			if bundle.User.HiddenFromNonModerators() && !h.viewerIsModerator(viewer) {
				return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_OBJECT", "No such object.", "dc94d745-1262-4e63-a17d-fecaa57efc82"))
			}
			// profile を読めなかったら、自己紹介などの抜けた利用者を返さない (#4519)。
			// 見せない人の判定の後に置き、障害の間も応答で有無が分からないようにする。
			if bundle.ProfileErr != nil {
				slog.Error("ap/show: find local user profile", "userId", userID, "err", bundle.ProfileErr)
				return apierr.JSONInternalError(c)
			}
			return c.JSON(http.StatusOK, map[string]any{
				"type":   "User",
				"object": h.packUserForAPI(viewer, bundle.User, bundle.Profile),
			})
		}
	}

	// リモートオブジェクトをフェッチしてType判定
	// Note の場合は ResolveNote でローカルDBに取り込み、local ID を返す。
	// これにより後続の notes/reactions/create などが local note を見つけられる。
	//
	// fetchRequestFailed: fetch が 404/410 (= 不在) 以外の理由 (5xx / network /
	// timeout) で失敗したときに立てる。webfinger fallback も失敗した場合に
	// NO_SUCH_OBJECT ではなく REQUEST_FAILED (81b539cf) を返すための記録。
	fetchRequestFailed := false
	// **取り込み済みのリモートの投稿は、外へ取りに行かずに返す** (upstream の
	// fetchAny も DB を先に引く、#3915)。取りに行くと、配送で届いているフォロワー
	// 限定の投稿でも instance actor では見えず、照会した人の鍵で取り直すことに
	// なり、要らないのに「誰が照会したか」を相手に伝える。見られない人には
	// packNoteForAPI が隠す。
	if h.noteRepo != nil {
		found, err := h.noteRepo.FindByURI(uri)
		// DB 障害のときも外へ取りに行かない (#4517)。取りに行くと、上の理由で
		// 避けている照会した人の鍵での取り直しが起きうる。
		if err != nil && !lookupMiss(err) {
			slog.Error("ap/show: find note by uri", "err", err)
			return apierr.JSONInternalError(c)
		}
		if err == nil && found.UserHost != nil {
			// 包むのに作者と埋め込みが要るので、他の経路と同じく関係ごと読み直す。
			n, err := h.noteRepo.FindByIDWithRelations(found.ID)
			if err != nil && !lookupMiss(err) {
				slog.Error("ap/show: load note", "noteId", found.ID, "err", err)
				return apierr.JSONInternalError(c)
			}
			if err == nil {
				return c.JSON(http.StatusOK, map[string]any{
					"type":   "Note",
					"object": h.packNoteForAPI(middleware.GetUser(c), n),
				})
			}
		}
	}
	// 取り込み済みのリモートの利用者も、文書を取りに行かずに解決へ進む (本家の
	// fetchAny と同じ、#4585)。解決は DB の行を返し、古ければ取り直す。
	if h.remoteResolver != nil {
		known, err := h.userService.FindByURI(uri)
		if err != nil && !lookupMiss(err) {
			slog.Error("ap/show: find user by uri", "err", err)
			return apierr.JSONInternalError(c)
		}
		if err == nil && known != nil && !known.IsLocal() {
			if remoteUser, err := h.remoteResolver.ResolveActorAllowCrossHost(uri); err == nil {
				return c.JSON(http.StatusOK, map[string]any{
					"type":   "User",
					"object": h.packUserForAPI(middleware.GetUser(c), remoteUser, h.userService.GetProfile(remoteUser.ID)),
				})
			}
		}
	}
	if h.remoteFetcher != nil {
		data, fetchErr := h.remoteFetcher.FetchObject(uri)
		// instance actor に見せなかった (401 / 403 / 404) ものは、照会した人の鍵で
		// 取り直す (#3915)。フォロワー限定・指名の投稿は、署名した人で見せるかを
		// 決めるサーバーなら、これで取れる。取れたときだけ viewerKey が立ち、取り
		// 込みでもその鍵を使う。
		var viewerKey *activitypub.PrivateKey
		if retried, key, retryErr, ok := h.refetchAsViewer(middleware.GetUser(c), uri, fetchErr); ok {
			data, viewerKey, fetchErr = retried, key, retryErr
		}
		switch {
		case fetchErr != nil:
			// 404 / 410 は「不在」なので NO_SUCH_OBJECT 経路へ。それ以外は
			// REQUEST_FAILED 候補として記録 (webfinger fallback を先に試す)。
			var se *activitypub.StatusError
			if !(errors.As(fetchErr, &se) && (se.StatusCode == http.StatusNotFound || se.StatusCode == http.StatusGone)) {
				fetchRequestFailed = true
			}
		default:
			var parsed map[string]any
			if json.Unmarshal(data, &parsed) != nil {
				// fetch できたが JSON として不正 → RESPONSE_INVALID (70193c39)。
				// upstream ap/show.ts の responseInvalid / requestFailed は httpStatusCode を
				// 持たないので、kind client の既定どおり400で返す (#4122)。
				return c.JSON(http.StatusBadRequest, apierr.Error("RESPONSE_INVALID", "Response from remote server is invalid.", "70193c39-54f3-4813-82f0-70a680f7495b"))
			}
			// AP object は id 必須。欠落は upstream の `object.id == null` →
			// responseInvalid に対応する。
			if objID, _ := parsed["id"].(string); objID == "" {
				return c.JSON(http.StatusBadRequest, apierr.Error("RESPONSE_INVALID", "Response from remote server is invalid.", "70193c39-54f3-4813-82f0-70a680f7495b"))
			}
			// `type` は配列で来ることがある (JSON-LD の `@type` は配列表現が
			// 正規)。string 決め打ちだと Note / Article / Question の分岐を
			// 外れ、fallback は actor 解決しか試さないので **400
			// NO_SUCH_OBJECT** になる。upstream は `getApType` 経由なので
			// 先頭要素を採って解決する (#2662)。
			t := activitypub.TypeOf(parsed["type"])
			switch t {
			// upstream の `validPost` (type.ts) と同じ集合。Note 取り込み側は
			// type を見ないので、ここで落とすと PeerTube の `Video` や
			// Mobilizon の `Event` の URL を貼ったときだけ 400 になる
			// (inbox 経由の `Create(Video)` は既に通るので経路で結果が違う、
			// #2662)。
			case "Note", "Question", "Article", "Audio", "Document", "Image", "Page", "Video", "Event":
				if h.remoteResolver != nil {
					remoteNote, err := h.resolveRemoteNote(uri, viewerKey)
					if err == nil {
						return c.JSON(http.StatusOK, map[string]any{
							"type":   "Note",
							"object": h.packNoteForAPI(middleware.GetUser(c), remoteNote),
						})
					}
					// 凍結した投稿者の投稿は、下の生の文書でも見せない。
					if errors.Is(err, corefederation.ErrAuthorSuspended) {
						return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_OBJECT", "No such object.", "dc94d745-1262-4e63-a17d-fecaa57efc82"))
					}
				}
				// Resolver 無し or ResolveNote 失敗時は raw AP JSON を返す。**返す前に、
				// 取得した文書の id のホストにも同じ判定を当てる** (#3563)。リダイレクトで
				// 別のホストの文書が返ると、入口の判定 (要求した URI) をすり抜けた
				// 拒否中のホストの中身を、resolver が取り込みを拒んだ後でそのまま返す。
				if objID, _ := parsed["id"].(string); h.federationDenied(objID) {
					return c.JSON(http.StatusBadRequest, apierr.Error("FEDERATION_NOT_ALLOWED", "Federation for this host is not allowed.", "974b799e-1a29-4889-b706-18d4dd93e266"))
				}
				return c.JSON(http.StatusOK, map[string]any{
					"type":   "Note",
					"object": parsed,
				})
			case "Person", "Service", "Application", "Organization", "Group":
				if h.remoteResolver != nil {
					if remoteUser, err := h.remoteResolver.ResolveActorAllowCrossHost(uri); err == nil {
						return c.JSON(http.StatusOK, map[string]any{
							"type":   "User",
							"object": h.packUserForAPI(middleware.GetUser(c), remoteUser, h.userService.GetProfile(remoteUser.ID)),
						})
					}
				}
			}
		}
	}

	// フェッチ失敗 or Type 不明の場合は ResolveActor を試す (webfinger 経由の
	// /@user URL に対する fetch が失敗するケースがあるため)。
	if h.remoteResolver != nil {
		if remoteUser, err := h.remoteResolver.ResolveActorAllowCrossHost(uri); err == nil {
			return c.JSON(http.StatusOK, map[string]any{
				"type":   "User",
				"object": h.packUserForAPI(middleware.GetUser(c), remoteUser, h.userService.GetProfile(remoteUser.ID)),
			})
		}
	}

	// fetch が transport 失敗 (5xx / network) だった場合は REQUEST_FAILED、
	// それ以外 (404/410 / 純粋に不在) は NO_SUCH_OBJECT。
	if fetchRequestFailed {
		return c.JSON(http.StatusBadRequest, apierr.Error("REQUEST_FAILED", "Request failed.", "81b539cf-4f57-4b29-bc98-032c33c0792e"))
	}
	return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_OBJECT", "No such object.", "dc94d745-1262-4e63-a17d-fecaa57efc82"))
}

// apShowURIHost parses an ap/show URI and returns its hostname. Returns an
// error for non-http(s) schemes or a missing host so the caller can emit
// URI_INVALID (#1557)。
func apShowURIHost(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("ap: invalid uri")
	}
	return u.Hostname(), nil
}

// federationDenied reports whether uri points at a remote host that ap/show
// must not show: blocked / outside the federation allowlist, or running
// software listed in meta.inboxSuspendedSoftware. 解析できない URI と自ホストは
// false (呼び出し側が別に扱う)。
//
// 一覧とソフトウェアの判定は、**instance の行と同じ形 (punycode の小文字、既定で
// ないポートは残す。idnhost.HostPort) にしてから引く。** upstream の
// isFederationAllowedUri も、ポートを残した extractDbHost で引く。Hostname() のままだと、
// ソフトウェアの判定 (行を完全一致で引く) は IDN 表記や既定でないポートの URI で
// 素通りし、許可の一覧は同じホスト名の別のポートにまで広がる (#4188)。
//
// 自ホストの判定だけは Hostname() で見る。localHost はポートを持たない
// config.Hostname なので、既定でないポートで動くと自分の URI を拒否してしまう。
func (h *Handler) federationDenied(uri string) bool {
	host, err := apShowURIHost(uri)
	if err != nil || host == "" || host == h.localHost {
		return false
	}
	gateHost := apShowGateHost(uri)
	if h.hostBlocker != nil && (h.hostBlocker.IsBlocked(gateHost) || !h.hostBlocker.IsAllowed(gateHost)) {
		return true
	}
	return h.softwareBlocker != nil && h.softwareBlocker.IsSuspended(gateHost)
}

// apShowGateHost returns the host of uri in the form instance rows use
// (punycode, lower case, non-default port kept). 解析できなければ空文字。
func apShowGateHost(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return idnhost.HostPort(u)
}

// lookupMiss reports whether a lookup error means there is nothing to serve
// (missing, hidden, or not a local object) rather than a failed read.
//
// 列に入らない ID (NUL など) は、repository が引く前に not-found にする (#3025)
// ので、ここでは見なくてよい。
func lookupMiss(err error) bool {
	return errors.Is(err, http.ErrNotSupported) ||
		errors.Is(err, corenote.ErrNoteNotFound) ||
		errors.Is(err, coreuser.ErrUserNotFound) ||
		repository.IsNotFound(err)
}

// resolveLocal attempts to resolve a local URI to an AP object.
func (h *Handler) resolveLocal(uri string) (any, error) {
	if noteID := h.localObjectID(uri, "notes"); noteID != "" {
		n, err := h.queryService.Show(nil, noteID)
		if err != nil {
			return nil, err
		}
		// remote note は local-domain の id/uri で render すると別オブジェクトに
		// なってしまうので local 専用 (#1873)。error 返しで caller は remote fetch
		// → NO_SUCH_OBJECT へフォールバックする。
		if n.UserHost != nil && *n.UserHost != "" {
			return nil, http.ErrNotSupported
		}
		note, err := h.renderer.RenderNote(n, h.idGen)
		if err != nil {
			return nil, err
		}
		return note, nil
	}
	if userID := h.localObjectID(uri, "users"); userID != "" {
		bundle, err := h.userService.ShowByID(userID)
		if err != nil {
			return nil, err
		}
		// remote user (local aidx id を持つ) を local-domain actor として render
		// すると id/url/featured が誤った自ドメイン URI になるので local 専用
		// (#1873。連合向けの User/Followers/Following/Outbox/Featured handler は
		// 既に Host guard 済みだが、この admin ap/get 経路だけ漏れていた)。
		if !bundle.User.IsLocal() {
			return nil, http.ErrNotSupported
		}
		// profile を読めなかったら Person を作らない (#4519)。呼び出し側は 500 にする。
		if bundle.ProfileErr != nil {
			return nil, bundle.ProfileErr
		}
		keypair, err := h.keypairRepo.FindByUserID(bundle.User.ID)
		if err != nil {
			return nil, err
		}
		return h.renderer.RenderPerson(bundle.User, bundle.Profile, keypair.PublicKey, h.lookupEd25519PublicKey(bundle.User)), nil
	}
	return nil, http.ErrNotSupported
}

// localObjectID returns <id> when uri is this server's /<kind>/<id> URL
// (kind is "notes" or "users"), and "" otherwise.
//
// **ホスト (punycode、ポート込み) が自分の URL と一致するときだけローカルと
// みなす。** ホストの判定は upstream の ApDbResolverService.parseUri と同じ。
// 以前は URI のどこかに /notes/ があれば後ろを ID としていたので、他のホストの
// URL がこちらの同じ ID の投稿・利用者に解決されていた。ホストが違えば "" を返し、
// 呼び出し側はリモートの解決へ進む。パスは parseUri より狭く、2 つの要素
// ちょうどに限る (parseUri は /notes/<id>/<rest> や末尾のスラッシュも <id> として
// 引く。旧実装は <id>/<rest> を ID として引いて見つからなかったので、以前から
// ローカルとしては引けていない)。
// クエリとフラグメント (#main-key) は見ない。
func (h *Handler) localObjectID(uri, kind string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	if !h.isLocalHost(u) {
		return ""
	}
	segs := strings.Split(u.Path, "/")
	if len(segs) != 3 || segs[0] != "" || segs[1] != kind || segs[2] == "" {
		return ""
	}
	return segs[2]
}

// isLocalHost reports whether u's authority is this server's.
//
// 自分の URL (config.url) が配線されていればポート込みで比べる。無ければ
// config.Hostname (ポートなし) と比べ、どちらも無ければローカルとみなさない
// (見知らぬホストを自分と取り違える向きには倒さない)。
func (h *Handler) isLocalHost(u *url.URL) bool {
	if h.selfOrigin != nil {
		return idnhost.HostPort(u) == idnhost.HostPort(h.selfOrigin)
	}
	if h.localHost != "" {
		return idnhost.Puny(u.Hostname()) == idnhost.Puny(h.localHost)
	}
	return false
}

// viewerIsModerator reports whether viewer is a moderator. 匿名と未配線は false。
func (h *Handler) viewerIsModerator(viewer *model.User) bool {
	return viewer != nil && h.moderatorChecker != nil && h.moderatorChecker.IsModerator(viewer.ID)
}

// packNoteForAPI packs a note with the full Note entity schema, matching
// upstream ap/show which returns noteEntityService.pack(note, me, {detail:true})
// for the {type:'Note', object} branch (#1557). Previously this returned an
// ad-hoc minimal object (id/text/userId/visibility + 4-field user).
func (h *Handler) packNoteForAPI(viewer *model.User, n *model.Note) entity.NoteEntity {
	// embedded renote/reply を viewer 可視性で hide する (#1536 / #1557)。本家
	// noteEntityService.pack(note, me) は me 視点で embed を hideNote する。これを
	// 欠くと followers/specified note を引用/返信した note 経由で非可視本文が ap/show
	// から漏れる IDOR になる。ap/show は RequireAuth なので viewer は通常非 nil だが、
	// nil でも notehide が fail-closed (followers/specified embed を hide) する。
	arr := []entity.NoteEntity{h.entityPacker.PackNote(n, h.idGen)}
	// **投稿そのものも、見られない viewer には隠す** (upstream の pack は skipHide
	// を付けずに呼ぶので、hideNote が投稿そのものにも掛かる)。ap/show は照会した人の
	// 鍵で取り直して、フォロワー限定・指名の投稿を取り込む (#3915)。取り込んだ後に
	// 別の利用者が同じ URL を照会し、相手のサーバーがそれを返したとき、こちらの
	// フォローの記録では見られない人に本文を返さない。
	h.noteHider.HideStoredNotes(viewer, arr)
	return arr[0]
}

// packUserForAPI packs a user with the UserDetailedNotMe schema, matching
// upstream ap/show which returns userEntityService.pack(user, me,
// {schema:'UserDetailedNotMe'}) for the {type:'User', object} branch (#1557).
// Previously this returned an ad-hoc minimal object (id/username/name/host).
func (h *Handler) packUserForAPI(viewer *model.User, u *model.User, profile *model.UserProfile) any {
	if u == nil {
		return map[string]any{}
	}
	d := h.entityPacker.PackUserDetailed(u, profile, h.idGen)
	// ピン留めと移行先は users/show と同じ規則で埋める (#3330)。
	if h.detailExtras != nil {
		h.detailExtras.FillDetailedExtras(context.Background(), viewer, u, profile, &d)
	}
	// upstream は pack(user, me, {schema:'UserDetailedNotMe'}) で me!=null のとき
	// relation block (isFollowing/isBlocking 等) を埋める。authed viewer に同じ
	// relation を載せる (#1778)。anonymous / self は Apply 内で no-op。
	if viewer != nil {
		h.relation.Apply(&d, viewer.ID, u, profile)
	}
	return d
}

// Note handles GET /notes/:id with ActivityPub content negotiation.
// AP clients receive the AS Note object; browser reloads are handed
// off to the frontend fallback so the SPA renders the note permalink.
func (h *Handler) Note(c *echo.Context) error {
	// Vary: Accept は AP / browser の両分岐を持つすべての response に必要
	// (upstream も /notes/:note の先頭で立てる)。302 が加わったことで、これが
	// 無いと中間キャッシュが AP 向け 302 をブラウザに配る混線が現実になる。
	vary.Add(c.Response().Header(), "Accept")
	c.Response().Header().Set("Cache-Control", "no-store")
	if !wantsActivityJSON(c.Request().Header.Get("Accept")) {
		return h.serveNonAP(c)
	}
	// federation 無効 (mode=none) なら AP serve しない (#1879)。browser (非AP) 経路は
	// 上で serveNonAP に流れるので、ローカル web UI は影響しない。
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	noteID := c.Param("id")
	// 署名の無い GET には公開ノートだけを返す (viewer=nil)。CanSeeNote(nil) は
	// public / home を通すので、upstream の visibility ∈ {public, home} フィルタと
	// 一致する。それ以外は、署名した人が見てよいときだけ返す (#3914)。
	n, err := h.showNoteForFetch(c, noteID)
	if err != nil {
		slog.Error("ap: find note", "noteId", noteID, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	if n == nil {
		return c.NoContent(http.StatusNotFound)
	}
	h.seedAPNote(c, n)
	// **localOnly は AP で serve しない** (upstream は query で localOnly: false
	// を強制)。CanSeeNote は可視性しか見ず、連合可否である localOnly を
	// 通してしまうため、ここで明示的に弾く。
	if n.LocalOnly {
		return c.NoContent(http.StatusNotFound)
	}
	// リモートノートは原本 URI へリダイレクトする (upstream
	// ActivityPubServerService の /notes/:note と同じ)。これが無いと、他サーバー
	// がこのインスタンスの URL 経由で第三サーバーの投稿を照会したとき、
	// リダイレクトを辿って権威サーバーから取得する経路が 404 で途切れる (#2505)。
	if n.UserHost != nil {
		// uri が無い・userHost が自ホストを指す、はデータ異常。upstream と
		// 同じく 500 にする (404 だと「無い」と区別できず調査の足掛かりを失う)。
		// 空文字列も弾くのは upstream との意図的な差 (upstream は null しか見ず
		// Location が空になる)。
		//
		// 自ホスト照合は素の比較 (EqualFold)。upstream の isSelfHost は puny
		// 正規化 + port 込みだが、この分岐はデータ異常の検出であって可視性の
		// 境界ではないので、既存の federation gate (h.localHost の比較) と
		// 同じ割り切りに揃える。
		if n.URI == nil || *n.URI == "" ||
			(h.localHost != "" && strings.EqualFold(*n.UserHost, h.localHost)) {
			return c.NoContent(http.StatusInternalServerError)
		}
		// fastify の reply.redirect 既定と同じ 302。
		return h.redirectAP(c, http.StatusFound, *n.URI)
	}
	if h.localFederationObserver != nil {
		author, err := h.resolveAPAuthor(c, n)
		if err != nil {
			if errors.Is(err, coreuser.ErrUserNotFound) {
				return c.NoContent(http.StatusNotFound)
			}
			return c.NoContent(http.StatusInternalServerError)
		}
		available, err := h.requireAPUser(c, author, "note")
		if err != nil {
			return c.NoContent(http.StatusInternalServerError)
		}
		if !available {
			return c.NoContent(http.StatusNotFound)
		}
	}
	// プラグインが配送先を絞ったノートは、外したホストと、署名の無い照会には
	// 見せない (#4199)。無いのと区別が付かないよう 404 にする。条件を読めない
	// ときは 503 にする (#4202)。作者が連合できるかの確認の後に置く。前に置くと、
	// 障害のあいだは平常時なら 404 を返す作者 (連合を止めた・凍結された) の
	// ノートも 503 になり、相手が取り直しを続ける。
	if status := h.deliveryRuleStatus(c, n); status != 0 {
		return c.NoContent(status)
	}
	note, err := h.referenceRenderer(c).RenderNote(n, h.idGen)
	if err != nil {
		slog.Error("ap: render note", "noteId", n.ID, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	return h.writeAPJSON(c, note)
}

// Featured handles GET /users/:id/collections/featured, serving the local
// user's pinned notes as an OrderedCollection (upstream
// ActivityPubServerService.featured, #1876)。actor が advertise する featured URI に
// 対応する。pinned note は inline 出力 (pagination 無し、upstream と同じ)。
//
// upstream と同じく !localOnly かつ visibility ∈ {public, home} の note のみ serve し、
// followers/specified/localOnly な pinned note を unauthenticated AP へ leak させない。
func (h *Handler) Featured(c *echo.Context) error {
	vary.Add(c.Response().Header(), "Accept")
	c.Response().Header().Set("Cache-Control", "no-store")
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	id := c.Param("id")
	bundle, err := h.userService.ShowByID(id)
	if err != nil {
		return userLookupFailed(c, id, err)
	}
	// local user 専用 (remote actor の featured collection は serve しない)。
	// 退会したローカルの利用者は actor と同じく 404 (#4385)。
	if !bundle.User.IsLocal() || bundle.User.IsDeleted {
		return c.NoContent(http.StatusNotFound)
	}
	available, err := h.requireAPUser(c, bundle.User, "collection")
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	if !available {
		return c.NoContent(http.StatusNotFound)
	}
	notes, err := h.userService.ListPinnedNotes(id)
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	items := make([]any, 0, len(notes))
	renderer := h.referenceRenderer(c)
	listed := make([]*model.Note, 0, len(notes))
	for _, n := range notes {
		h.seedAPNote(c, n)
		// upstream featured の filter: !localOnly && visibility ∈ {public, home}。
		if n.LocalOnly || (n.Visibility != model.NoteVisibilityPublic && n.Visibility != model.NoteVisibilityHome) {
			continue
		}
		listed = append(listed, n)
	}
	// 配送先の条件は、上で出すと決めたノートだけに問い合わせる。固定ノート全部を
	// 渡すと、障害のあいだ、出すものが無い (localOnly や非公開だけを固定した)
	// 利用者も 503 になり、固定ノートの無い利用者 (200) と見分けが付く (#4202)。
	hidden, unavailable := h.hiddenByDeliveryRules(c, listed)
	if unavailable {
		// 一覧から外すと、相手は固定したノートが外されたと受け取る (#4202)。
		return c.NoContent(http.StatusServiceUnavailable)
	}
	for _, n := range listed {
		// 配送先を絞ったノートは、照会できる相手にだけ出す (#4199)。
		if hidden[n.ID] {
			continue
		}
		rn, err := renderer.RenderNote(n, h.idGen)
		if err != nil {
			slog.Error("ap: render featured note", "noteId", n.ID, "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		available, err := h.validateAPReferences(c, rn)
		if err != nil {
			slog.Error("ap: validate featured note references", "noteId", n.ID, "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		if !available {
			continue
		}
		// collection 直下に embed するので per-note @context は外す
		// (upstream renderNote は bare object を返し、@context は collection 側のみ)。
		rn.Context = nil
		items = append(items, rn)
	}
	// totalItems は filter 後の件数 (upstream は renderedNotes.length)。
	col := h.renderer.RenderOrderedCollection(h.renderer.URLs().UserFeatured(id), len(items), "", "", items)
	activitypub.AddContext(col)
	return h.writeAPJSON(c, col)
}

// DecorationSource resolves a local user's worn avatar decorations into what
// the `_cheripia_decorations` collection sends (#4262). It is satisfied by
// *avatardecoration.FederationSource.
type DecorationSource interface {
	Resolve(raw []byte) ([]avatardecoration.FederatedEntry, error)
}

// SetDecorationSource wires the resolver the decoration collection uses
// (#4262). Without it the collection is always empty.
func (h *Handler) SetDecorationSource(s DecorationSource) {
	h.decorationSource = s
}

// Decorations handles GET /users/:id/collections/decorations, serving the
// local user's avatar decorations in cheripia's format (#4262). The actor
// advertises this URI as `_cheripia_decorations`.
//
// **Cache-Control は他の AP の collection と同じ no-store にする。** cheripia は
// `public, max-age=180` を付けるが、Elythia はローカル専用への切り替え (#3852)
// などで、その利用者の AP をすぐに止める必要がある。
func (h *Handler) Decorations(c *echo.Context) error {
	vary.Add(c.Response().Header(), "Accept")
	c.Response().Header().Set("Cache-Control", "no-store")
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	id := c.Param("id")
	// 使うのは利用者の行だけなので、profile は引かない (ShowByID だと 1 回多く読む)。
	user, err := h.resolveAPUser(c, id)
	if err != nil {
		if lookupMiss(err) {
			return c.NoContent(http.StatusNotFound)
		}
		// **DB 障害を not-found に丸めない** (#2799)。404 は相手に「無い」と伝わる。
		slog.Error("ap: find user for avatar decorations", "userId", id, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	// actor (apUserInfo) と同じく、凍結した人と退会した人は 404 にする。
	if !user.IsLocal() || user.IsSuspended || user.IsDeleted {
		return c.NoContent(http.StatusNotFound)
	}
	available, err := h.requireAPUser(c, user, "collection")
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	if !available {
		return c.NoContent(http.StatusNotFound)
	}
	var entries []avatardecoration.FederatedEntry
	if h.decorationSource != nil {
		entries, err = h.decorationSource.Resolve(user.AvatarDecorations)
		if err != nil {
			// 空で返すと、相手は装飾を外したと受け取る。
			slog.Error("ap: resolve avatar decorations", "userId", id, "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
	}
	sources := make([]activitypub.DecorationSource, 0, len(entries))
	for _, e := range entries {
		sources = append(sources, activitypub.DecorationSource{
			URL: e.Image.URL, Name: e.Image.Name, Summary: e.Image.Summary,
			Angle: e.Angle, FlipH: e.FlipH, OffsetX: e.OffsetX, OffsetY: e.OffsetY,
			Scale: e.Scale, Opacity: e.Opacity,
		})
	}
	col := h.renderer.RenderDecorationCollection(id, sources)
	activitypub.AddContext(col)
	return h.writeAPJSON(c, col)
}

// Followers handles GET /users/:id/followers (#1877)。
func (h *Handler) Followers(c *echo.Context) error {
	return h.serveFollowCollection(c, true)
}

// Following handles GET /users/:id/following (#1877)。
func (h *Handler) Following(c *echo.Context) error {
	return h.serveFollowCollection(c, false)
}

// serveFollowCollection serves the followers / following OrderedCollection
// for a local user (upstream ActivityPubServerService.followers/following, #1877)。
// followers=true なら followers、false なら following。
//
// privacy: profile の followers/followingVisibility が public 以外なら 403
// (unauthenticated AP request では公開リストのみ serve、upstream と同じ)。
// base (page!=true) は totalItems + first link、?page=true は cursor ページングで
// 相手側の actor URI を返す。
func (h *Handler) serveFollowCollection(c *echo.Context, followers bool) error {
	vary.Add(c.Response().Header(), "Accept")
	c.Response().Header().Set("Cache-Control", "no-store")
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	if h.followingRepo == nil {
		return c.NoContent(http.StatusNotFound)
	}
	userID := c.Param("id")
	bundle, err := h.userService.ShowByID(userID)
	if err != nil {
		return userLookupFailed(c, userID, err)
	}
	// 退会したローカルの利用者は actor と同じく 404 (#4385)。行もノートも
	// 残るので、ここで止めないとコレクションから中身が読める。
	if !bundle.User.IsLocal() || bundle.User.IsDeleted {
		return c.NoContent(http.StatusNotFound)
	}
	available, err := h.requireAPUser(c, bundle.User, "collection")
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	if !available {
		return c.NoContent(http.StatusNotFound)
	}

	// privacy gate: public 以外 (followers / private) は unauthenticated には出さない。
	// profile を読めなかったときは 500 にする (#4519、upstream も findOneByOrFail で
	// 500)。403 だと相手には「非公開」と伝わる。
	if bundle.ProfileErr != nil {
		slog.Error("ap: find profile for follow collection", "userId", bundle.User.ID, "err", bundle.ProfileErr)
		return c.NoContent(http.StatusInternalServerError)
	}
	// profile の行が無い場合は fail-closed で 403 にする。public default にすると
	// private 設定の follower list を一時的に leak し、しかも max-age=180 で 3 分
	// cache されてしまう (#1877 review)。
	if bundle.Profile == nil {
		return c.NoContent(http.StatusForbidden)
	}
	vis := bundle.Profile.FollowersVisibility
	if !followers {
		vis = bundle.Profile.FollowingVisibility
	}
	if vis != model.FollowingVisibilityPublic {
		return c.NoContent(http.StatusForbidden)
	}

	urls := h.renderer.URLs()
	partOf := urls.UserFollowers(userID)
	totalItems := bundle.User.FollowersCount
	if !followers {
		partOf = urls.UserFollowing(userID)
		totalItems = bundle.User.FollowingCount
	}

	// index page: totalItems + first link (upstream renderOrderedCollection)。
	if c.QueryParam("page") != "true" {
		col := h.renderer.RenderOrderedCollection(partOf, totalItems, partOf+"?page=true", "", nil)
		activitypub.AddContext(col)
		return h.writeAPJSON(c, col)
	}

	// paginated page: cursor (= Following row id) で id DESC ページング。
	const limit = 10
	// **カーソルは列に入る値だけ通す (#3025 と同じ判断)。** この経路は未認証で
	// 叩けるので、`?cursor=%00` や `?cursor=%80` をそのまま `id < ?` へ載せると
	// PostgreSQL が SQLSTATE 22021 でクエリごと落とし、**誰でも 500 とエラー
	// ログを任意に生成できる**。JSON body と違いクエリパラメータは
	// percent-decode した生のバイト列がそのまま届く。
	//
	// cursor は untilId 相当 (`id < ?`) なので `NormalizeCursor` の untilID 側に
	// 渡す。**空に倒して 200 を返さない** — 空文字は「カーソル無し = 先頭から」の
	// 意味なので、利用者が指定した位置と無関係なページを正しい応答として返して
	// しまう。
	_, cursor, cursorOK := id.NormalizeCursor(nil, "", c.QueryParam("cursor"), nil, nil)
	if !cursorOK {
		return c.NoContent(http.StatusBadRequest)
	}
	var rows []*model.Following
	if followers {
		rows, err = h.followingRepo.ListFollowersBefore(userID, cursor, limit+1)
	} else {
		rows, err = h.followingRepo.ListFollowingBefore(userID, cursor, limit+1)
	}
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	inStock := len(rows) == limit+1
	if inStock {
		rows = rows[:limit]
	}

	counterpartIDs := make([]string, 0, len(rows))
	for _, f := range rows {
		if followers {
			counterpartIDs = append(counterpartIDs, f.FollowerID)
		} else {
			counterpartIDs = append(counterpartIDs, f.FolloweeID)
		}
	}
	items, err := h.resolveActorURIs(c, counterpartIDs)
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}

	// cursor は client 由来なので URL-encode して reflect する (upstream encodeURIComponent
	// 相当)。aidx id は URL-safe だが、不正な cursor で id field が壊れないようにする。
	pageID := partOf + "?page=true"
	if cursor != "" {
		pageID += "&cursor=" + url.QueryEscape(cursor)
	}
	next := ""
	if inStock && len(rows) > 0 {
		next = partOf + "?page=true&cursor=" + url.QueryEscape(rows[len(rows)-1].ID)
	}
	page := h.renderer.RenderOrderedCollectionPage(pageID, totalItems, items, partOf, "", next)
	activitypub.AddContext(page)
	return h.writeAPJSON(c, page)
}

// resolveActorURIs maps a list of user IDs to their actor URIs (local:
// /users/<id>, remote: user.uri), preserving order and dropping unresolved /
// URI-less users. upstream renderFollowUser → getUserUri 相当 (#1877)。
func (h *Handler) resolveActorURIs(c *echo.Context, ids []string) ([]any, error) {
	if len(ids) == 0 {
		return []any{}, nil
	}
	bundles, err := h.userService.ShowManyByIDs(ids)
	if err != nil {
		return nil, err
	}
	userByID := make(map[string]*model.User, len(bundles))
	for _, b := range bundles {
		userByID[b.User.ID] = b.User
	}
	out := make([]any, 0, len(ids))
	for _, uid := range ids {
		u := userByID[uid]
		if u == nil {
			continue
		}
		available, err := h.observeLocalUserOnce(c, u, "collection")
		if err != nil {
			return nil, err
		}
		if !available {
			continue
		}
		if uri := h.actorURI(u); uri != "" {
			out = append(out, uri)
		}
	}
	return out, nil
}

// actorURI returns the canonical actor URI for a user: local → /users/<id>,
// remote → stored uri. Empty for a remote user with no uri (skipped by caller)。
func (h *Handler) actorURI(u *model.User) string {
	if u.IsLocal() {
		return h.renderer.URLs().UserURI(u.ID)
	}
	if u.URI != nil {
		return *u.URI
	}
	return ""
}

// Outbox handles GET /users/:id/outbox, serving the local user's public/home
// (non-localOnly) notes as Create/Announce activities in an OrderedCollection
// (upstream ActivityPubServerService.outbox, #1878)。
func (h *Handler) Outbox(c *echo.Context) error {
	vary.Add(c.Response().Header(), "Accept")
	c.Response().Header().Set("Cache-Control", "no-store")
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	if h.noteRepo == nil {
		return c.NoContent(http.StatusNotFound)
	}
	userID := c.Param("id")
	bundle, err := h.userService.ShowByID(userID)
	if err != nil {
		return userLookupFailed(c, userID, err)
	}
	// 退会したローカルの利用者は actor と同じく 404 (#4385)。行もノートも
	// 残るので、ここで止めないとコレクションから中身が読める。
	if !bundle.User.IsLocal() || bundle.User.IsDeleted {
		return c.NoContent(http.StatusNotFound)
	}
	available, err := h.requireAPUser(c, bundle.User, "collection")
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	if !available {
		return c.NoContent(http.StatusNotFound)
	}

	partOf := h.renderer.URLs().UserOutbox(userID)
	totalItems := bundle.User.NotesCount

	// index page: totalItems + first link (upstream renderOrderedCollection)。
	// upstream は last link (since_id=<min>) も出すが ObjectId 前提の sentinel な
	// ので、aidx の mk-go では first + next 走査のみで完結させ last は省略する。
	if c.QueryParam("page") != "true" {
		col := h.renderer.RenderOrderedCollection(partOf, totalItems, partOf+"?page=true", "", nil)
		activitypub.AddContext(col)
		return h.writeAPJSON(c, col)
	}

	// **カーソルは列に入る値だけ通す (#3025 と同じ判断)。** outbox も未認証で
	// 叩けるので、`?until_id=%00` をそのまま `id < ?` へ載せると PostgreSQL が
	// クエリごと落として 500 になる。詳細は Followers 側のコメント。
	sinceID, untilID, cursorOK := id.NormalizeCursor(nil, c.QueryParam("since_id"), c.QueryParam("until_id"), nil, nil)
	if !cursorOK {
		return c.NoContent(http.StatusBadRequest)
	}
	// upstream: since_id と until_id を同時指定したら 400。
	if sinceID != "" && untilID != "" {
		return c.NoContent(http.StatusBadRequest)
	}
	const limit = 20
	notes, err := h.noteRepo.ListPublicByUserID(userID, untilID, sinceID, limit)
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	// since_id 指定時は ASC で返るので、collection の新しい順 (DESC) に揃えるため反転。
	if sinceID != "" {
		for i, j := 0, len(notes)-1; i < j; i, j = i+1, j-1 {
			notes[i], notes[j] = notes[j], notes[i]
		}
	}

	items := make([]any, 0, len(notes))
	// 配送先を絞ったノートは、照会できる相手にだけ出す (#4199)。
	// 件数 (totalItems) は数えたままにする。数を減らすと、絞ったノートの有無が
	// 件数の差から分かる。
	hidden, unavailable := h.hiddenByDeliveryRules(c, notes)
	if unavailable {
		// 空のページを返すと、相手はノートが無いと受け取る (#4202)。
		return c.NoContent(http.StatusServiceUnavailable)
	}
	for _, n := range notes {
		if hidden[n.ID] {
			continue
		}
		h.seedAPNote(c, n)
		item, err := h.packOutboxActivity(c, bundle.User, n)
		if err != nil {
			slog.Error("ap: render outbox item", "noteId", n.ID, "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		// 確認のために作ったバイト列を、そのままページに載せる (#4585)。
		data, err := json.Marshal(item)
		if err != nil {
			slog.Error("ap: marshal outbox item", "noteId", n.ID, "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		available := true
		if h.localFederationObserver != nil {
			available, err = h.validateAPReferenceData(c, data)
		}
		if err != nil {
			slog.Error("ap: validate outbox item references", "noteId", n.ID, "err", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		if available {
			items = append(items, json.RawMessage(data))
		}
	}

	pageID := partOf + "?page=true"
	if sinceID != "" {
		pageID += "&since_id=" + url.QueryEscape(sinceID)
	}
	if untilID != "" {
		pageID += "&until_id=" + url.QueryEscape(untilID)
	}
	prev, next := "", ""
	if len(notes) > 0 {
		prev = partOf + "?page=true&since_id=" + url.QueryEscape(notes[0].ID)
		next = partOf + "?page=true&until_id=" + url.QueryEscape(notes[len(notes)-1].ID)
	}
	page := h.renderer.RenderOrderedCollectionPage(pageID, totalItems, items, partOf, prev, next)
	activitypub.AddContext(page)
	return h.writeAPJSON(c, page)
}

// NoteActivity handles GET /notes/:id/activity (upstream
// ActivityPubServerService の /notes/:note/activity、#2507)。
//
// renderer は Create / Announce の activity id として `<note URI>/activity` を
// **外向きに広告している** (RenderCreate / RenderAnnounce)。この route が無いと、
// 広告した id を dereference しに来た他サーバーが 404 を受け取る。
func (h *Handler) NoteActivity(c *echo.Context) error {
	// upstream も vary(Accept) を立てる。この route は AP 専用で HTML 変種は
	// 無く、Accept で分岐しない点も upstream と同じ。
	vary.Add(c.Response().Header(), "Accept")
	c.Response().Header().Set("Cache-Control", "no-store")
	if h.federationDisabled() {
		return c.NoContent(http.StatusForbidden)
	}
	noteID := c.Param("id")
	n, err := h.showNoteForFetch(c, noteID)
	if err != nil {
		slog.Error("ap: find note", "noteId", noteID, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	if n == nil {
		return c.NoContent(http.StatusNotFound)
	}
	h.seedAPNote(c, n)
	// upstream は userHost: IsNull で**ローカル専用** (リモートノートの activity
	// はこのサーバーの発行物ではないので、redirect でなく 404)。visibility は
	// showNoteForFetch が見て (署名の無い GET には public / home だけ)、localOnly は
	// ここで弾く (Note と同じ)。
	if n.UserHost != nil || n.LocalOnly {
		return c.NoContent(http.StatusNotFound)
	}
	if h.localFederationObserver != nil {
		author, err := h.resolveAPAuthor(c, n)
		if err != nil {
			if errors.Is(err, coreuser.ErrUserNotFound) {
				return c.NoContent(http.StatusNotFound)
			}
			return c.NoContent(http.StatusInternalServerError)
		}
		available, err := h.requireAPUser(c, author, "note")
		if err != nil {
			return c.NoContent(http.StatusInternalServerError)
		}
		if !available {
			return c.NoContent(http.StatusNotFound)
		}
	}
	// プラグインが配送先を絞ったノートは、外したホストと、署名の無い照会には
	// 見せない (#4199)。無いのと区別が付かないよう 404 にする。条件を読めない
	// ときは 503 にする (#4202)。作者が連合できるかの確認の後に置く。前に置くと、
	// 障害のあいだは平常時なら 404 を返す作者 (連合を止めた・凍結された) の
	// ノートも 503 になり、相手が取り直しを続ける。
	if status := h.deliveryRuleStatus(c, n); status != 0 {
		return c.NoContent(status)
	}
	author := n.User
	if author == nil {
		// preload が無い経路でも activity は author の ID しか使わない。
		author = &model.User{ID: n.UserID}
	}
	activity, err := h.packOutboxActivity(c, author, n)
	if err != nil {
		slog.Error("ap: render note activity", "noteId", n.ID, "err", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	// 単体で返すので @context を付け直す (outbox 埋め込みでは外している)。
	activitypub.AddContext(activity)
	return h.writeAPJSON(c, activity)
}

// packOutboxActivity renders an outbox item: a pure renote becomes an Announce,
// everything else a Create (upstream packActivity, #1878)。embed するので
// per-activity @context は外す (collection 側が持つ)。
func (h *Handler) packOutboxActivity(c *echo.Context, author *model.User, n *model.Note) (any, error) {
	if corenote.IsPureRenote(n) && n.RenoteID != nil && *n.RenoteID != "" {
		targetURI, err := h.renoteTargetURI(c, *n.RenoteID, n.Renote)
		if err != nil {
			return nil, err
		}
		if targetURI != "" {
			ann := h.renderer.RenderAnnounce(author, n.ID, targetURI, n.Visibility, h.idGen)
			ann.Context = nil
			return ann, nil
		}
		// target を解決できないときは Create にフォールバック (shape は valid のまま)。
	}
	create, err := h.referenceRenderer(c).RenderCreate(n, h.idGen)
	if err != nil {
		return nil, err
	}
	create.Context = nil
	return create, nil
}

// renoteTargetURI resolves a renote target note id to its AP URI
// (local → /notes/<id>, remote → stored uri)。
//
// 読み取りの失敗は error で返す。「無い」と同じに扱うと、リノートを本文の空な
// ノートの Create として返してしまう。
//
// loaded はノートと一緒に読んだリノート先 (無ければ nil)。
func (h *Handler) renoteTargetURI(c *echo.Context, targetID string, loaded *model.Note) (string, error) {
	// 未配線なら解決不能として扱う (呼び出し側が Create にフォールバックする)。
	// panic で 500 になるより shape の valid な Create を返す方が良い。
	if h.noteRepo == nil {
		return "", nil
	}
	t := loaded
	if t == nil || t.ID != targetID {
		var err error
		t, err = h.noteRepo.FindByID(targetID)
		if err != nil && !repository.IsNotFound(err) {
			return "", err
		}
		if err != nil || t == nil {
			return "", nil
		}
	}
	h.seedAPNote(c, t)
	if t.UserHost == nil || *t.UserHost == "" {
		return h.renderer.URLs().NoteURI(t.ID), nil
	}
	if t.URI != nil {
		return *t.URI, nil
	}
	return "", nil
}
