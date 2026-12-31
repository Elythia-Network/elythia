package users

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/meself"
	"github.com/elythia-network/elythia/internal/api/notehide"
	"github.com/elythia-network/elythia/internal/api/optional"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/api/userrelation"
	corefollowing "github.com/elythia-network/elythia/internal/core/following"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/core/ugcvisibility"
	"github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/core/userpack"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/remoteurl"
	"github.com/elythia-network/elythia/internal/misc/strlimit"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
)

// ChartHook is invoked after a user/show request resolves so the
// chart subsystem can record the profile pageview and the
// activeUsers Read event. パッケージ間の循環依存を避けるため
// interface で受け取る (実装は core/chart/charthook)。
type ChartHook interface {
	OnUserShow(ownerID, viewerID, visitorKey string)
}

// Handler handles user-related API endpoints.
type Handler struct {
	// relationCache は閲覧者のミュート・ブロックの一覧を要求をまたいで持つ
	// (#3607)。nil なら repository から読む。
	relationCache      *repository.RelationCache
	userService        *user.Service
	followingService   *corefollowing.Service
	noteRepo           repository.NoteRepository
	idGen              id.Generator
	chartHook          ChartHook
	abuseRepo          repository.AbuseReportRepository
	followingRepo      repository.FollowingRepository
	memoRepo           repository.UserMemoRepository
	relationReader     repository.UserRelationReader
	blockingRepo       repository.BlockingRepository
	rolePolicyProvider role.PolicyProvider
	proxyFollow        ProxyFollowEnqueuer
	abuseCreated       AbuseReportCreatedNotifier
	mutingRepo         repository.MutingRepository
	// channelMutingRepo は users/notes (withChannelNotes) の post-fetch filter で
	// チャンネルミュートを効かせるために使う。未配線なら no-op。
	channelMutingRepo    repository.ChannelMutingRepository
	renoteMutingRepo     repository.RenoteMutingRepository
	followRequestRepo    repository.FollowRequestRepository
	instanceRepo         repository.InstanceRepository
	emojiRepo            repository.EmojiRepository
	bufReader            entity.BufferedReactionsReader
	userListFavoriteRepo UserListFavoriteRepository
	userListRepo         repository.UserListRepository
	// userListEventPub は update-membership で withReplies が変わった際に
	// userListStream へ userUpdated を流し、接続中の userList channel の snapshot を
	// live 更新するために使う (#2051)。未配線なら通知しない。
	userListEventPub UserListMembershipEventPublisher
	clipRepo         repository.ClipRepository
	clipFavoriteRepo repository.ClipFavoriteRepository
	// clipNoteRepo は users/clips の notesCount を clip_note の実カウントで
	// 出すために使う (#2243)。未配線時は notesCount を省略する。
	clipNoteRepo repository.ClipNoteRepository
	flashRepo    repository.FlashRepository
	galleryRepo  repository.GalleryRepository
	pageRepo     repository.PageRepository
	piningRepo   repository.UserNotePiningRepository
	fieldRes     *entity.NoteFieldResolver
	// metaRepo / localHost は pinned-users 用 (#2791 で router.go の inline
	// closure から移設)。
	metaRepo  repository.MetaRepository
	localHost string
	serverURL string
	// userRepo は users/notes / users/search-by-username-and-host 経由で
	// 表示する note list の hardMutedWords filter (#787) に使う。
	userRepo repository.UserRepository
	// noteReactionRepo は users/reactions endpoint で reactor 視点の reaction
	// list を取得するために使う (#821 PR-D)。
	noteReactionRepo repository.NoteReactionRepository
	// remoteStatsFetcher は remote user の users/show で notesCount /
	// followersCount / followingCount を origin instance から取得して上書き
	// 表示するための fetcher (#943)。nil なら local 観測値を fallback。
	remoteStatsFetcher RemoteStatsFetcher
	// featuredOnView は、フォローされていないリモートの人のピン留めを、プロフィールを
	// 開いたときに取りに行く (#4436)。nil なら取りに行かない。
	featuredOnView FeaturedOnViewRequester
	// moderatorChecker は users/reactions で viewer が moderator/admin かを
	// 判定し、remote user / 非 public reactions の閲覧制限を bypass するため
	// に使う (upstream の iAmModerator 経路)。
	moderatorChecker ModeratorChecker
	// ugcVisibility は meta.ugcVisibilityForVisitor。'local' (既定) のとき匿名
	// visitor に remote user プロフィールを出さない (upstream users/show、#2106 S3)。
	ugcVisibility string
	// ugcVisibilityFn は live lookup (起動時の焼き込みを避ける)。
	ugcVisibilityFn func() string
	// driveFileRepo は users/pages で page の attachedFiles / eyeCatchingImage を
	// drive file から解決するのに使う (#1662)。未配線なら両 field は default。
	driveFileRepo repository.DriveFileRepository
	// featuredRanking は users/featured-notes の per-user engagement ランキング
	// (#1687)。nil 時 (= 未配線 / test) は SQL count-DESC fallback を使う。
	featuredRanking FeaturedRankingReader
	// selfPacker は閲覧者自身を MeDetailed へ昇格させ、/api/i の handler で未読・
	// role・ピン留めを埋める (#3784)。未配線なら補完せずに昇格だけする。
	selfPacker *meself.Packer
	// noteHider は閲覧者が見てはいけない投稿の中身を隠す (#3786)。未配線だと
	// 匿名の閲覧者への ugcVisibilityForVisitor が効かないので、NewHandler の
	// 必須の引数で受ける (#3817)。
	noteHider *notehide.Hider
	// modLog は admin/show-user-notes で調べたことを残す (#3424)。
	modLog ModLogger
	// entityPacker は利用者や投稿を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3790、#3792)。組み立てで渡す。
	entityPacker *entity.Packer
}

// SetSelfPacker wires the Packer that promotes the viewer's own entry into
// MeDetailed. Unset promotes without the handler-only fields.
func (h *Handler) SetSelfPacker(p *meself.Packer) { h.selfPacker = p }

// FeaturedRankingReader reads the per-user engagement ranking for
// users/featured-notes (#1687). 循環依存回避のため narrow interface
// (実装は core/featured.Service)。
type FeaturedRankingReader interface {
	GetPerUserNotesRanking(ctx context.Context, userID string, threshold int) ([]string, error)
}

// SetFeaturedRanking wires the per-user engagement ranking reader (#1687).
// nil 注入時は SQL count-DESC fallback。
func (h *Handler) SetFeaturedRanking(r FeaturedRankingReader) {
	h.featuredRanking = r
}

// SetDriveFileRepo wires the drive file repo used by users/pages to resolve a
// page's attachedFiles / eyeCatchingImage (#1662)。
func (h *Handler) SetDriveFileRepo(r repository.DriveFileRepository) {
	h.driveFileRepo = r
}

// RemoteStatsFetcher abstracts the federation.RemoteStatsFetcher so wiring is
// nil-tolerant (= test handler doesn't need a real federation package).
type RemoteStatsFetcher interface {
	Fetch(ctx context.Context, host, username string) *RemoteUserStatsView
}

// RemoteUserStatsView mirrors federation.RemoteUserStats. 同型を package に
// import せず interface 経由で渡せるようにするための view 構造体。
type RemoteUserStatsView struct {
	NotesCount     int
	FollowersCount int
	FollowingCount int
}

// FeaturedOnViewRequester fetches a remote user's pinned notes in the
// background when their profile is opened (#4436).
// *federation.FeaturedOnView implements it.
type FeaturedOnViewRequester interface {
	Request(u *model.User)
}

// SetFeaturedOnView wires the pinned-note fetch on profile views (#4436).
func (h *Handler) SetFeaturedOnView(f FeaturedOnViewRequester) {
	h.featuredOnView = f
}

// SetRemoteStatsFetcher wires the remote stats fetcher (#943).
func (h *Handler) SetRemoteStatsFetcher(f RemoteStatsFetcher) {
	h.remoteStatsFetcher = f
}

// ModeratorChecker reports whether a user holds moderator / administrator
// privileges. core/role.Service implements it. Narrowing to this interface
// avoids importing core/role into the handler.
type ModeratorChecker interface {
	IsModerator(userID string) bool
	IsAdministrator(userID string) bool
}

// SetModeratorChecker wires the moderator check used by users/reactions so a
// moderator/admin viewer can see any user's reactions (incl. remote), matching
// upstream's `if (!iAmModerator) { ...isRemoteUser/publicReactions checks }`.
// nil keeps the gate strict (= test fixture / unwired)。
func (h *Handler) SetModeratorChecker(m ModeratorChecker) {
	h.moderatorChecker = m
}

// SetUGCVisibility sets the meta.ugcVisibilityForVisitor policy used to hide
// remote user profiles from anonymous visitors when set to "local" (#2106 S3).
func (h *Handler) SetUGCVisibility(v string) {
	h.ugcVisibility = v
}

// ugcVisibilityNow resolves the current policy.
func (h *Handler) ugcVisibilityNow() string {
	if h.ugcVisibilityFn != nil {
		return h.ugcVisibilityFn()
	}
	return h.ugcVisibility
}

// visitorHidesAllNotes reports whether ugcVisibilityForVisitor = none hides
// every note from viewer. Mirrors upstream generateVisibilityQuery's
// `me == null && ugcVisibilityForVisitor === 'none'` → `1=0`.
func (h *Handler) visitorHidesAllNotes(viewer *model.User) bool {
	return viewer == nil && ugcvisibility.HidesAll(h.ugcVisibilityNow())
}

// AbuseReportCreatedNotifier tells moderators about a newly created report
// (in-app notification / admin stream / abuseReport system webhook)。実装は
// core/abuse.CreatedNotifier で、連合経由の Flag も同じものを呼ぶ (#3256)。
type AbuseReportCreatedNotifier interface {
	NotifyCreated(ctx context.Context, report *model.AbuseUserReport, reporter, target *model.User)
}

// SetAbuseReportCreatedNotifier wires the notifications for new reports.
// nil なら通知しない (= test)。
func (h *Handler) SetAbuseReportCreatedNotifier(n AbuseReportCreatedNotifier) {
	h.abuseCreated = n
}

// SetUserRepo wires a UserRepository so users/notes filters out notes that
// match the viewer's hardMutedWords (#787) and so users/reactions can run
// the IS_REMOTE_USER / REACTIONS_NOT_PUBLIC access control (#821 PR-D).
// 本番では必ず wire される (internal/server の wiring_accounts.go で、組み立てのときに呼ばれる)。
// unwired の場合 users/reactions は access control を skip して
// noteReactionRepo の有無に応じて空配列か list を返す test 互換 path に
// 落ちる (= production 影響なし、test 用 fall-through)。
// UserListMembershipEventPublisher publishes membership events (here:
// userUpdated for a withReplies change) to userListStream:{listId} (#2051)。
type UserListMembershipEventPublisher interface {
	PublishUserListEvent(listID, eventType string, body any)
}

// SetUserListEventPublisher wires the userListStream publisher used to live-update
// connected userList channels when update-membership changes withReplies (#2051)。
func (h *Handler) SetUserListEventPublisher(p UserListMembershipEventPublisher) {
	h.userListEventPub = p
}

func (h *Handler) SetUserRepo(r repository.UserRepository) {
	h.userRepo = r
}

// SetServerURL records the canonical instance URL used to recognize local
// ActivityPub actor URIs.
func (h *Handler) SetServerURL(u string) {
	h.serverURL = u
}

// resolveUserIDByURI resolves an ActivityPub actor URI to a local user ID via
// a local DB lookup only (no remote fetch). Canonical local actor URIs are
// looked up by ID because local users have a NULL URI column; other URIs use
// FindByURI. Used by UserDetailed.ResolveMoveTargets to fill movedTo /
// alsoKnownAs. Returns ("", false) when unwired or unknown.
func (h *Handler) resolveUserIDByURI(uri string) (string, bool) {
	// 解決の実装は meUpdated と同じ user.NewMoveTargetResolver に寄せる。片方だけを直すと、
	// /api/i・users/show・meUpdated の結果が食い違う (#4064)
	return user.NewMoveTargetResolver(h.userRepo, activitypub.NewURLBuilder(h.serverURL).LocalUserIDFromURI)(uri)
}

// SetNoteReactionRepo wires the NoteReactionRepository for users/reactions
// (= reactor 視点の reaction list、#821 PR-D)。
func (h *Handler) SetNoteReactionRepo(r repository.NoteReactionRepository) {
	h.noteReactionRepo = r
}

// SetNoteFieldResolver wires the shared resolver that fills Files /
// MyReaction / Channel on packed notes including embedded Renote / Reply
// (#426)。
func (h *Handler) SetNoteFieldResolver(r *entity.NoteFieldResolver) {
	h.fieldRes = r
}

// SetPiningRepo wires the user_note_pining repository used to fill
// pinnedNoteIds / pinnedNotes on /api/users/show.
func (h *Handler) SetPiningRepo(r repository.UserNotePiningRepository) {
	h.piningRepo = r
}

// SetClipRepo attaches a ClipRepository for users/clips.
func (h *Handler) SetClipRepo(r repository.ClipRepository) { h.clipRepo = r }

// SetClipFavoriteRepo attaches a ClipFavoriteRepository so users/clips can
// resolve favoritedCount / isFavorited (#1562).
func (h *Handler) SetClipFavoriteRepo(r repository.ClipFavoriteRepository) { h.clipFavoriteRepo = r }

// SetClipNoteRepo attaches a ClipNoteRepository so users/clips can report
// notesCount for the owner (#2243).
func (h *Handler) SetClipNoteRepo(r repository.ClipNoteRepository) { h.clipNoteRepo = r }

// SetFlashRepo attaches a FlashRepository for users/flashs.
func (h *Handler) SetFlashRepo(r repository.FlashRepository) { h.flashRepo = r }

// SetGalleryRepo attaches a GalleryRepository for users/gallery/posts.
func (h *Handler) SetGalleryRepo(r repository.GalleryRepository) { h.galleryRepo = r }

// SetPageRepo attaches a PageRepository for users/pages.
func (h *Handler) SetPageRepo(r repository.PageRepository) { h.pageRepo = r }

// SetMemoRepo attaches a UserMemoRepository for users/update-memo.
func (h *Handler) SetMemoRepo(r repository.UserMemoRepository) {
	h.memoRepo = r
}

// viewerRelationRepos returns the Repos bundle used to populate viewer->target
// relation fields on packed users (users/show, users/recommendation,
// get-frequently-replied-users)。二重実装を避けるため抽出 (#1802 / #1973)。
func (h *Handler) viewerRelationRepos() userrelation.Repos {
	return userrelation.Repos{
		Following:     h.followingRepo,
		Blocking:      h.blockingRepo,
		Muting:        h.mutingRepo,
		RenoteMuting:  h.renoteMutingRepo,
		FollowRequest: h.followRequestRepo,
		Memo:          h.memoRepo,
		Relation:      h.relationReader,
	}
}

// SetFollowingRepo attaches a FollowingRepository for follow relation queries.
func (h *Handler) SetFollowingRepo(r repository.FollowingRepository) {
	h.followingRepo = r
}

// ProxyFollowEnqueuer makes the proxy account follow remote users added to a
// list (#1704)。実装は core/userlist.ProxyFollower。
type ProxyFollowEnqueuer interface {
	EnqueueProxyFollow(remoteUserIDs []string)
}

// SetProxyFollow wires the proxy-follow enqueuer used by create-from-public when
// remote users are copied into the new list (#1704). nil 時は skip。
func (h *Handler) SetProxyFollow(p ProxyFollowEnqueuer) {
	h.proxyFollow = p
}

// SetRenoteMutingRepo attaches a RenoteMutingRepository for renote mute status queries.
func (h *Handler) SetRenoteMutingRepo(r repository.RenoteMutingRepository) {
	h.renoteMutingRepo = r
}

// SetFollowRequestRepo attaches a FollowRequestRepository for pending request queries.
func (h *Handler) SetFollowRequestRepo(r repository.FollowRequestRepository) {
	h.followRequestRepo = r
}

// SetInstanceRepo attaches an InstanceRepository for remote user instance info.
func (h *Handler) SetInstanceRepo(r repository.InstanceRepository) {
	h.instanceRepo = r
}

// SetEmojiRepo attaches an EmojiRepository for custom emoji resolution.
func (h *Handler) SetEmojiRepo(r repository.EmojiRepository) {
	h.emojiRepo = r
}

// SetReactionReader wires a BufferedReactionsReader so PackNote / PackNotes
// can merge in-flight buffered reaction deltas (#647)。
func (h *Handler) SetReactionReader(r entity.BufferedReactionsReader) {
	h.bufReader = r
}

func (h *Handler) reactionReader() entity.BufferedReactionsReader {
	return h.bufReader
}

// instanceLookup adapts instanceRepo to entity.InstanceLookup. Returns nil
// when no repo is wired ((*entity.Packer).PackNotes treats nil as "skip Instance").
func (h *Handler) instanceLookup() entity.InstanceLookup {
	if h.instanceRepo == nil {
		return nil
	}
	return h.instanceRepo
}

// emojiLookup adapts emojiRepo to entity.EmojiLookup. Returns nil
// when no repo is wired ((*entity.Packer).PackNotes treats nil as "skip Emoji").
func (h *Handler) emojiLookup() entity.EmojiLookup {
	if h.emojiRepo == nil {
		return nil
	}
	return h.emojiRepo
}

// populateUserEmojis resolves custom emoji names in user.Emojis to URLs and
// sets lite.Emojis. PackNotes経由でなくUserLite/UserDetailedを直接返す
// パス (users/show等) で使用する。
//
// ローカルの利用者は本家と同じく解決しない (entity.EmojiResolver.PopulateUserEmojis
// 参照、#3270)。
func (h *Handler) populateUserEmojis(u *model.User, lite *entity.UserLite) {
	if h.emojiRepo == nil || u == nil || lite == nil || len(u.Emojis) == 0 || u.Host == nil {
		return
	}
	// 上限の前に取り込んだ行もあるので、先頭の MaxUserEmojis 件だけを引く。
	emojis, err := h.emojiRepo.FindManyByNamesAndHost(strlimit.UniqueFirst(u.Emojis, model.MaxUserEmojis), u.Host)
	if err != nil || len(emojis) == 0 {
		return
	}
	m := make(map[string]string, len(emojis))
	for _, e := range emojis {
		// 形の崩れた URL の絵文字は、解決できなかったものとして載せない。
		url, ok := remoteurl.EmojiURL(e.PublicURL, e.OriginalURL, true)
		if !ok {
			continue
		}
		m[e.Name] = url
	}
	lite.Emojis = m
}

// ValidListState reports whether state is an accepted value for the public
// /users listing. upstream users.ts:35 の state enum は ['all','alive']
// (default 'all'); 空文字列は default 'all' として許容する。範囲外は ajv 同様に
// reject する想定 (#1996)。
func ValidListState(state string) bool {
	switch state {
	case "", "all", "alive":
		return true
	default:
		return false
	}
}

// NewHandler creates a new users Handler.
// followingService, noteRepo, idGen are optional for the bare /show endpoint.
//
// noteHider applies the per-viewer hideNote gate to the notes this handler
// packs (#3786) and entityPacker is the Packer it packs entities with (#3790).
// rolePolicyProvider enforces the userListLimit / userEachUserListsLimit role
// policies on users/lists/create-from-public (#1550); nil skips the limit gate.
// metaRepo backs /pinned-users and the blocked-host filter. ugcVisibilityFn is
// a live lookup of meta.ugcVisibilityForVisitor that gates remote profiles for
// anonymous visitors (#2106 S3); it is read on every request so that changing
// the setting takes effect without a restart. channelMutingRepo, mutingRepo and
// blockingRepo back the users/notes mute/block filters and the
// blocked-by-target check. relationReader fetches the users/show relation block
// in one statement (#3608); without it the block is read with one query per
// relation and the response is the same.
func NewHandler(
	userService *user.Service,
	followingService *corefollowing.Service,
	noteRepo repository.NoteRepository,
	idGen id.Generator,
	noteHider *notehide.Hider,
	entityPacker *entity.Packer,
	rolePolicyProvider role.PolicyProvider,
	metaRepo repository.MetaRepository,
	ugcVisibilityFn func() string,
	channelMutingRepo repository.ChannelMutingRepository,
	mutingRepo repository.MutingRepository,
	blockingRepo repository.BlockingRepository,
	relationReader repository.UserRelationReader,
) *Handler {
	return &Handler{
		userService:        userService,
		followingService:   followingService,
		noteRepo:           noteRepo,
		idGen:              idGen,
		noteHider:          noteHider,
		entityPacker:       entityPacker,
		rolePolicyProvider: rolePolicyProvider,
		metaRepo:           metaRepo,
		ugcVisibilityFn:    ugcVisibilityFn,
		channelMutingRepo:  channelMutingRepo,
		mutingRepo:         mutingRepo,
		blockingRepo:       blockingRepo,
		relationReader:     relationReader,
	}
}

// SetChartHook attaches a ChartHook invoked after Show successfully
// resolves a profile.
func (h *Handler) SetChartHook(c ChartHook) {
	h.chartHook = c
}

// ShowRequest is the request body for users/show.
type ShowRequest struct {
	UserID   *string  `json:"userId"`
	UserIDs  []string `json:"userIds"`
	Username *string  `json:"username"`
	Host     *string  `json:"host"`
}

// isBlockedByTarget reports whether targetID has blocked the viewer (i.e. the
// viewer is blocked BY the target). Used by users/notes・reactions・featured-notes
// to early-return [] like upstream's userIdsWhoBlockingMe.has(ps.userId) (#1547)。
// viewer==nil / repo 未配線なら false。
func (h *Handler) isBlockedByTarget(viewer *model.User, targetID string) bool {
	if viewer == nil || h.blockingRepo == nil {
		return false
	}
	blocked, err := h.blockingRepo.Exists(targetID, viewer.ID)
	return err == nil && blocked
}

// applyModerationNote sets UserDetailed.moderationNote when the viewer is a
// moderator, mirroring upstream UserEntityService.ts:574
// (iAmModerator ? profile.moderationNote ?? ” : undefined)。非 moderator には
// 何もしない (= JSON で omit、#1547)。
func (h *Handler) applyModerationNote(d *entity.UserDetailed, iAmModerator bool, profile *model.UserProfile) {
	if !iAmModerator {
		return
	}
	note := ""
	if profile != nil && profile.ModerationNote != nil {
		note = *profile.ModerationNote
	}
	d.ModerationNote = &note
}

// Show handles POST /api/users/show.
// TS互換: userIds (配列) が渡された場合は UserDetailed の配列を返す (#1547)。
// userId / username が渡された場合は単体 UserDetailed を返す。
func (h *Handler) Show(c *echo.Context) error {
	var req ShowRequest
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}

	// upstream show.ts は isModerator = roleService.isModerator(me) を入口で
	// 1 回だけ評価し、単体/バルク両モードの suspended user 露出制御に使う。
	// moderatorChecker が未配線 (nil) / 匿名 viewer なら false = fail-closed。
	viewer := middleware.GetUser(c)
	iAmModerator := viewer != nil && h.moderatorChecker != nil && h.moderatorChecker.IsModerator(viewer.ID)

	// userIds が指定されている場合はバルクモード (UsersBulkと同等)。
	// JSON "userIds":[] は空スライス (len==0) として届く。nil はフィールド未指定。
	if req.UserIDs != nil {
		if len(req.UserIDs) > 100 {
			// 本家 2026.12.1 と同じく、切り詰めずにエラーにする。切り詰めると、呼び出し側は
			// 残りの利用者が居ないものとして扱う
			return c.JSON(http.StatusBadRequest, apierr.Error("TOO_MANY_USER_IDS", "Too many userIds.", "3c2b5348-2d79-4fc9-b7fa-0ea4d3325ab3"))
		}
		// 旧実装は ShowByID をループで呼んで最大 200 round-trip の N+1 を
		// 出していた (#503)。ShowManyByIDs は 2 batch query で済む。
		// instance は #277 と同じく 1 回の batch で resolve する。
		bundles, err := h.userService.ShowManyByIDs(req.UserIDs)
		if err != nil {
			return apierr.JSONInternalError(c)
		}
		// upstream show.ts:136-141 は非 moderator に isSuspended:false を強制して
		// suspended user を除外する。物理削除待ちか行保持かを問わず local deleted
		// user も非 moderator から隠すが、remote user と moderator の既存契約は維持する。
		visible := make([]*user.UserWithProfile, 0, len(bundles))
		// upstream show.ts は匿名 visitor かつ ugcVisibilityForVisitor='local' のとき
		// where 句に `host: IsNull()` を足し、remote user をエラーにせず黙って省く。
		// 'none' はこの経路では見ていない (単体指定と同じく upstream に合わせる)。
		hideRemote := viewer == nil && h.ugcVisibilityNow() == ugcvisibility.Local
		for _, b := range bundles {
			if !iAmModerator && b.User.HiddenFromNonModerators() {
				continue
			}
			if hideRemote && b.User.Host != nil {
				continue
			}
			visible = append(visible, b)
		}
		// upstream show.ts:151-153 は userIds バルクモードでも schema 'UserDetailed'
		// で pack する。旧実装は UserLite を返していた (#1547)。remote stats fetch は
		// list path 同様 N+1 回避のため bulk では行わない。モデレーター向けの項目・
		// 関係 (#2106 N2)・カウントのゲート・ピン留め・移行先・instance・絵文字は
		// 本家 packMany と同じく DetailedMany でまとめて組み、関係は getRelations と
		// 同じく関係ごとに 1 回の IN で引く (#3330)。自分の行は MeDetailed になる。
		users := make([]*model.User, len(visible))
		profiles := make(map[string]*model.UserProfile, len(visible))
		for i, b := range visible {
			users[i] = b.User
			if b.Profile != nil {
				profiles[b.User.ID] = b.Profile
			}
		}
		out := h.packDetailedAll(c.Request().Context(), viewer, users, profiles)
		return c.JSON(http.StatusOK, out)
	}

	if req.UserID == nil && req.Username == nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "userId or username is required.", apierr.UUIDInvalidParam))
	}

	var (
		bundle *user.UserWithProfile
		err    error
	)
	if req.UserID != nil {
		bundle, err = h.userService.ShowByID(*req.UserID)
	} else {
		// #2106 S3: ugcVisibilityForVisitor='local' のとき、匿名 visitor が host 指定で
		// remote user を解決させること自体を resolve 前に弾く (upstream show.ts:157-159、
		// 未知 remote host への外向き resolve 誘発 = SSRF amplification も防ぐ)。
		if req.Host != nil && *req.Host != "" && viewer == nil && h.ugcVisibilityNow() == "local" {
			return apierr.JSONNoSuchUser(c)
		}
		// #2106 L10: upstream show.ts は lookup 前に username を trim する。前後空白を含む
		// リクエストでも usernameLower 一致するよう揃える。
		bundle, err = h.userService.ResolveByUsername(strings.TrimSpace(*req.Username), req.Host)
	}

	if err != nil {
		if errors.Is(err, user.ErrFailedToResolveRemoteUser) {
			return apierr.JSONFailedToResolveRemoteUser(c)
		}
		// **DB 障害を 404 に丸めない (#2792 / #2996)。** service は「行が無い」を
		// `ErrUserNotFound` に寄せるので、それ以外は接続断のような障害。
		// クライアントからは区別できず監視でも 5xx が立たないので、ここで分ける。
		if !errors.Is(err, user.ErrUserNotFound) {
			return apierr.JSONInternalError(c)
		}
		return apierr.JSONNoSuchUser(c)
	}

	if !h.singleVisible(viewer, iAmModerator, bundle) {
		return apierr.JSONNoSuchUser(c)
	}

	// フォローされていないリモートの人のピン留めは、解決の側では取りに行かない (#4436)。
	// ログインしている人が開いたときだけ、裏で取りに行く。未ログインの閲覧 (クローラを
	// 含む) で相手のサーバーへ要求を出させない。今回の応答には間に合わない。
	if h.featuredOnView != nil && viewer != nil && bundle.User.Host != nil {
		h.featuredOnView.Request(bundle.User)
	}

	// チャート集計はベストエフォート。匿名訪問者は visitor key として
	// 接続元の IP を使う (upstream show.ts も ip で数える。認証済みなら viewer id)。
	// RemoteAddr は ip:port で、接続ごとに port が変わるうえ、proxy の内側では
	// proxy のアドレスになる。trustProxy を見る RealIP で port を含めずに取る。
	// DB には IP のままではなく鍵付きのダイジェストで置く (charthook.OnUserShow)。
	if h.chartHook != nil {
		viewerID := ""
		visitorKey := ""
		if viewer != nil {
			viewerID = viewer.ID
		} else {
			visitorKey = c.RealIP()
		}
		h.chartHook.OnUserShow(bundle.User.ID, viewerID, visitorKey)
	}

	return c.JSON(http.StatusOK, h.packSingle(c.Request().Context(), viewer, iAmModerator, bundle))
}

// ShowForVisitor returns what users/show {userId} returns to a signed-out
// visitor, and false whenever users/show would answer with an error instead.
//
// 利用者のページの HTML に埋める中身 (misskey_clientCtx、#4271) はこれだけを通す。
// HTML の側で別に組み立てると、未ログインに伏せる規則 (凍結・削除、
// ugcVisibilityForVisitor、ピン留めの公開境界 #3310、カウントの公開範囲) に後から
// 入る修正が HTML だけ取り残される。
//
// **閲覧数のチャートは数えない。** 本家も HTML の組み立て (ClientServerService) では
// 数えず、クライアントが users/show を呼んだときだけ数える。HTML はクローラも取るので、
// ここで数えると JS を動かさない取得まで閲覧に入る。
//
// **その結果、未ログインの人が `/@acct` とそのタブ (`/@acct/notes` など) を開いた最初の
// 表示は数えない。** frontend の利用者のページ (pages/user/index.vue) は、埋めたものが
// あると users/show を呼ばないため。タブの切り替えも取り直さない。数えるのは、引っ張って
// 更新したとき (refreshUser) と、`/@acct/following`・`/@acct/followers` (埋めたものを読まず、
// 毎回 users/show を呼ぶ) を開いたとき。#4271 より前の Elythia は最初の表示も数えて
// いたので、未ログインの閲覧の数は減る (本家と同じ挙動になる)。
func (h *Handler) ShowForVisitor(ctx context.Context, userID string) (any, bool) {
	if userID == "" {
		return nil, false
	}
	bundle, err := h.userService.ShowByID(userID)
	if err != nil || !h.singleVisible(nil, false, bundle) {
		return nil, false
	}
	return h.packSingle(ctx, nil, false, bundle), true
}

// singleVisible reports whether the single-user form of users/show may return
// bundle to viewer (false = NO_SUCH_USER).
func (h *Handler) singleVisible(viewer *model.User, iAmModerator bool, bundle *user.UserWithProfile) bool {
	// upstream show.ts:173-175: 非 moderator viewer に対して suspended user は
	// 存在しないものとして扱い NO_SUCH_USER(4362f8dc...) を返す。物理削除待ちか
	// 行保持かを問わず local deleted user も同様に隠すが、remote user と moderator
	// の既存契約は維持する。匿名/未配線は iAmModerator=false で fail-closed。
	if !iAmModerator && bundle.User.HiddenFromNonModerators() {
		return false
	}

	// #2106 S3: ugcVisibilityForVisitor='local' のとき匿名 visitor に remote user を
	// 出さない (upstream show.ts:177-179)。userId 指定経路もここでカバーする。
	if viewer == nil && bundle.User.Host != nil && h.ugcVisibilityNow() == "local" {
		return false
	}

	return true
}

// packSingle packs the single-user users/show response for viewer. Show and
// ShowForVisitor share it so that the page HTML embeds exactly the API response.
func (h *Handler) packSingle(ctx context.Context, viewer *model.User, iAmModerator bool, bundle *user.UserWithProfile) any {
	detailed := h.entityPacker.PackUserDetailed(bundle.User, bundle.Profile, h.idGen)
	h.applyModerationNote(&detailed, iAmModerator, bundle.Profile)
	// moderator が他ユーザーを見るときは twoFactorEnabled/usePasswordLessLogin/
	// securityKeys を出す (upstream UserEntityService、#1781)。self-view は下の
	// AsMeDetailed が MeDetailed で常に出すため、ここでの set は shadow されて無害。
	entity.ApplyModeratorSecurityFields(&detailed, iAmModerator, bundle.Profile)

	// movedTo / alsoKnownAs を URI→ローカルID 解決して埋める (#1255)。単一
	// ユーザー path なので FindByURI は数回で済む。list path (followers 等) は
	// N+1 を避けるため解決せず null のまま (move banner は profile でのみ表示)。
	detailed.ResolveMoveTargets(bundle.User, h.resolveUserIDByURI)

	// remote user の場合は origin instance の /api/users/show から実際の counts
	// を取得して上書きする (#943)。Misskey TS は自インスタンス観測値のみ集計する
	// 仕様で remote user の数値が実体より小さく出るが、本拡張で「リモートサーバー
	// 上の実値」を表示する。失敗時は local 観測値 (PackUserDetailed の値) を
	// fallback として残す。
	//
	// **取得の条件を変えるときは、利用者のページの HTML の除外 (internal/server の
	// userClientCtx) も見直す。** HTML はこの取得を待たないよう、リモートの利用者には
	// ShowForVisitor の結果を埋めない (#4271)。取得がローカルの利用者でも走るように
	// なると、HTML がその取得を待つ。
	if h.remoteStatsFetcher != nil && bundle.User.Host != nil && *bundle.User.Host != "" {
		// 待つのは remoteStatsSingleTimeout まで。取得は裏で続いてキャッシュに入る
		// ので、間に合わなかった値は次に開いたときに出る (#4557)。
		statsCtx, cancel := context.WithTimeout(ctx, remoteStatsSingleTimeout)
		stats := h.remoteStatsFetcher.Fetch(statsCtx, *bundle.User.Host, bundle.User.Username)
		cancel()
		if stats != nil {
			detailed.NotesCount = stats.NotesCount
			// **ゲートが入れ直す値も更新する。** 表示値だけ書くと、後で
			// `GateCountVisibility` が元の値で上書きする。
			entity.OverrideRemoteCounts(&detailed, stats.FollowersCount, stats.FollowingCount)
		}
	}

	// リモートユーザーの場合、Instance情報を付与
	if bundle.User.Host != nil && h.instanceRepo != nil {
		if inst, err := h.instanceRepo.FindByHost(*bundle.User.Host); err == nil {
			detailed.Instance = &entity.InstanceLite{
				Name:            inst.Name,
				SoftwareName:    inst.SoftwareName,
				SoftwareVersion: inst.SoftwareVersion,
				IconURL:         inst.IconURL,
				FaviconURL:      inst.FaviconURL,
				ThemeColor:      inst.ThemeColor,
			}
		}
	}

	// ユーザーdisplayNameのカスタム絵文字を解決 (#330)
	h.populateUserEmojis(bundle.User, &detailed.UserLite)

	// Phase 7-3 (#245): ピン止めnote / ピン止めpage を埋める。viewer は
	// pinned note の myReaction を埋めるのに使う (#426)。
	h.fillPinned(ctx, viewer, bundle.User, bundle.Profile, &detailed)

	// viewer→target の relation block を共有 resolver で解決し detailed に反映する。
	// blocking/create・delete と同じ計算で、二重実装を避けるため抽出した (#1802)。
	// anonymous (viewer nil) / self は Apply 内で no-op。viewerIsFollowing は count /
	// followedMessage の viewer-dependent gate (#1558) でも参照する。
	viewerID := ""
	if viewer != nil {
		viewerID = viewer.ID
	}
	viewerIsFollowing := h.viewerRelationRepos().Apply(&detailed, viewerID, bundle.User, bundle.Profile)

	// viewer===target の self-view では upstream `pack(user, me)` 互換で
	// MeDetailed 拡張 field (isExplorable / noCrawle 等 11 個 + #985 で
	// 追加した notification 3 field) を merge して返す (#970)。これにより
	// frontend が `/api/users/show?username=me` 経由で自分のプロフィールを
	// 開いたとき、`/api/i` 経由の $i と field set を一致させられる。
	if viewer != nil && viewer.ID == bundle.User.ID {
		// 未読 / policies / roles / pinned は entity 層では計算できない。
		// meself が /api/i の handler (= 全依存を持つ) に委譲して埋めるので、
		// self-view の field set と値が /api/i と一致する。Enricher 未配線の
		// unit test 経路では MeDetailed の既定値のままになる。
		return h.selfPacker.PackMe(ctx, detailed, bundle.User, bundle.Profile)
	}
	// followers/following count を visibility で gate する (#1558)。ここに来るのは
	// non-self (anonymous 含む)。isMe=false、isFollowing は relation ブロックで
	// 解決済 (anonymous / 未配線なら false = 非 follower 扱い)。
	entity.GateCountVisibility(&detailed, false, iAmModerator, viewerIsFollowing)
	return detailed
}

// SearchRequest is the request body for users/search.
type SearchRequest struct {
	Query string     `json:"query"`
	Limit *jsnum.Int `json:"limit"`
	// Origin は upstream Misskey TS と同じ enum: "local" / "remote" /
	// "combined" (default)。空 / 不明値は "combined" 扱い (#763)。
	Origin string    `json:"origin"`
	Offset jsnum.Int `json:"offset"`
	// Detail は upstream search.ts:38 と同じく default true。false のとき
	// UserLite を返す (#1547)。
	Detail *bool `json:"detail"`
}

// Search handles POST /api/users/search.
func (h *Handler) Search(c *echo.Context) error {
	var req SearchRequest
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	// origin の enum 検証 (#763)。upstream Misskey TS は paramDef の
	// JSON schema で 不正値を 400 reject する。mk-go も同等にする。
	// 空文字列は default (combined) として許容。
	switch req.Origin {
	case "":
		req.Origin = repository.SearchOriginCombined
	case repository.SearchOriginLocal, repository.SearchOriginRemote, repository.SearchOriginCombined:
		// OK
	default:
		return apierr.JSONInvalidParam(c)
	}

	// meID を渡して muting 除外を効かせる (upstream UserSearchService、#1939)。
	viewer := middleware.GetUser(c)
	meID := ""
	if viewer != nil {
		meID = viewer.ID
	}
	users, err := h.userService.Search(req.Query, meID, limit, int(req.Offset), req.Origin)
	if err != nil {
		return apierr.JSONInternalError(c)
	}

	// detail は default true。false のとき UserLite を返す (upstream search.ts:56、#1547)。
	if req.Detail != nil && !*req.Detail {
		return c.JSON(http.StatusOK, h.packLites(users))
	}

	// users/search が検索結果 N 件ぶん per-row GetProfile を呼んでいた N+1 を
	// 1 batch query に置換する (#517)。本家 search.ts は packMany(users, me,
	// {schema}) なので、モデレーター向けの項目・関係 (#1980)・カウントのゲート・
	// ピン留め・移行先を DetailedMany でまとめて組む (#3330)。profile が読めない
	// 利用者のカウントは本人とモデレーター以外に伏せる。
	ctx := c.Request().Context()
	return c.JSON(http.StatusOK, h.packDetailedAll(ctx, viewer, users, h.userService.GetProfilesByUserIDs(userIDs(users))))
}

// NotesRequest is the request body for users/notes.
// withFiles / withReplies / withRenotes / withChannelNotes は upstream の
// paramDef と同じ optional boolean。pointer で受けることで JSON 上の
// "未指定" を upstream paramDef のデフォルトに置き換える経路を確保する
// (#1021)。
type NotesRequest struct {
	UserID           string     `json:"userId"`
	Limit            *jsnum.Int `json:"limit"`
	SinceID          string     `json:"sinceId"`
	UntilID          string     `json:"untilId"`
	SinceDate        *jsnum.Int `json:"sinceDate"`
	UntilDate        *jsnum.Int `json:"untilDate"`
	WithFiles        *bool      `json:"withFiles"`
	WithReplies      *bool      `json:"withReplies"`
	WithRenotes      *bool      `json:"withRenotes"`
	WithChannelNotes *bool      `json:"withChannelNotes"`
	// AllowPartial は upstream notes.ts:67 の fanout TL hint。mk-go は fanout TL
	// を持たないため挙動には影響しないが、param を受理して 400 を出さないために
	// 受ける (#1547)。
	AllowPartial *bool `json:"allowPartial"`
}

// Notes handles POST /api/users/notes.
func (h *Handler) Notes(c *echo.Context) error {
	var req NotesRequest
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}

	// #2106 L9: upstream notes.ts は user 存在確認をせず単に note を query するため、存在しない
	// userId では [] を返す (noSuchUser は meta の vestigial error)。404 でなく空配列に揃える。
	target, err := h.userService.ShowByID(req.UserID)
	if errors.Is(err, user.ErrUserNotFound) {
		return c.JSON(http.StatusOK, []any{})
	}
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("users/notes: load user failed", "userId", req.UserID, "err", err)
		return apierr.JSONInternalError(c)
	}
	viewer := middleware.GetUser(c)
	// 退会したローカルの利用者のノート (#3207 で行もノートも残る) は、モデレーター
	// 以外には居ない利用者と同じく空配列にする。凍結した利用者は本家と同じく
	// ノートを返すので、凍結ではなく退会で見る。
	if h.hidesDeletedUser(viewer, target.User) {
		return c.JSON(http.StatusOK, []any{})
	}

	// upstream paramDef のデフォルトに合わせる (= withFiles=false /
	// withReplies=false / withRenotes=true / withChannelNotes=false)。
	// withReplies は notes.ts:59 で default:false。以前は default=true と
	// 誤って扱っていた (#1547)。
	withFiles := false
	if req.WithFiles != nil {
		withFiles = *req.WithFiles
	}
	withReplies := false
	if req.WithReplies != nil {
		withReplies = *req.WithReplies
	}
	withRenotes := true
	if req.WithRenotes != nil {
		withRenotes = *req.WithRenotes
	}
	withChannelNotes := false
	if req.WithChannelNotes != nil {
		withChannelNotes = *req.WithChannelNotes
	}

	// upstream notes.ts:93 と同じく withReplies && withFiles の同時指定は
	// 非対応として弾く (BOTH_WITH_REPLIES_AND_WITH_FILES)。
	if withReplies && withFiles {
		return c.JSON(http.StatusBadRequest, apierr.Error("BOTH_WITH_REPLIES_AND_WITH_FILES", "Specifying both withReplies and withFiles is not supported", "91c8cb9f-36ed-46e7-9ca2-7df96ed6e222"))
	}

	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	sinceID, untilID, cursorOK := id.NormalizeCursor(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	viewerID := ""
	if viewer != nil {
		viewerID = viewer.ID
	}
	// viewer が target にブロックされている場合は空配列を返す (upstream
	// notes.ts:96-101 の userIdsWhoBlockingMe.has(ps.userId) 早期 return、#1547)。
	if h.isBlockedByTarget(viewer, req.UserID) {
		return c.JSON(http.StatusOK, []entity.NoteEntity{})
	}
	// upstream users/notes.ts は匿名 visitor に generateUgcVisibilityQueryForVisitor
	// (`none` → 1=0、`local` → note.userHost IS NULL) を掛ける。この一覧の行は全て
	// target 本人の投稿で、note.userHost は投稿者の host を写した列なので、条件は
	// target.Host だけで決まる。行単位で落とす代わりに入口で空を返すので、
	// ページの過少充填も起きない。remote のノートを renote した local 利用者の
	// 行は note.userHost が nil なので、upstream と同じく残る。
	if viewer == nil && ugcvisibility.HidesNote(h.ugcVisibilityNow(), target.User.Host) {
		return c.JSON(http.StatusOK, []entity.NoteEntity{})
	}
	// visibility は repository 側で LIMIT 前に push down する (#1418 review)。
	// post-fetch filter だとページ過少充填 + followers 判定の N+1 になるため。
	notes, err := h.noteRepo.ListByUserIDFiltered(req.UserID, viewerID, untilID, sinceID, limit, withFiles, withReplies, withRenotes, withChannelNotes)
	if err != nil {
		return apierr.JSONInternalError(c)
	}

	// muted-user / blocked-user / muted-instances / renote 入れ子変種を適用する
	// (#1636、upstream users/notes.ts の generateBaseNoteFilteringQuery 相当)。
	// users/reactions・users/featured (同 handler) と同じ post-fetch 経路。
	// ListByUserIDFiltered は visibility のみ push down するため、ミュート/
	// ブロックした相手の renote 連鎖や mute 対象 instance の note がここを通る
	// までフィルタされず漏れていた。set のロード/適用失敗は fail-closed で 500。
	sets, err := notesfilter.LoadMuteBlockSetsCached(h.relationCache, viewer, h.mutingRepo, h.blockingRepo, h.channelMutingRepo, h.userRepo)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// upstream notes.ts:214-217 は generateBaseNoteFilteringQuery に
	// excludeUserFromMute: ps.userId を渡し QueryService が
	// `muting.muteeId != :excludeId` を加える。viewer が target 本人を mute して
	// いても target のプロフィール note は mute filter から除外して表示するのが
	// 標準挙動 (mute した相手のページを直接開けば見える)。mute set から target を
	// 除いて同挙動にする (#1766)。block 判定は除外しない。
	delete(sets.MutedUserIDs, req.UserID)
	notes, err = notesfilter.ApplyMuteBlockChannel(notes, sets, h.noteRepo)
	if err != nil {
		return apierr.JSONInternalError(c)
	}

	notes = notesfilter.ApplyHardMute(h.userRepo, viewer, notes, h.idGen)
	// **ブロック済みインスタンスのノートを落とす** (upstream
	// generateBlockedHostQueryForNote)。`ListByUserIDFiltered` が push down
	// するのは visibility だけなので、ブロック後も既存のノートが出続けていた。
	blockedHosts, err := notesfilter.LoadBlockedHosts(h.metaRepo)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	notes = notesfilter.ApplyBlockedHosts(notes, blockedHosts)
	out := h.entityPacker.PackNotes(c.Request().Context(), notes, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	h.fieldRes.Apply(out, viewer)
	h.noteHider.HideEmbeds(viewer, out)
	return c.JSON(http.StatusOK, out)
}

// FollowersRequest is the request body for users/followers and users/following.
// upstream paramDef anyOf で {userId} または {username, host} を受ける (#1547)。
// offset は本家の paramDef に無いので、本家と同じく読まない (#3837)。
type FollowersRequest struct {
	// UserID は、本家と同じくキーがあるかで経路を分けるので、欠けと null と値を
	// 見分ける (#3837)。
	UserID    optional.Nullable[string] `json:"userId"`
	Username  *string                   `json:"username"`
	Host      *string                   `json:"host"`
	Limit     *jsnum.Int                `json:"limit"`
	SinceID   string                    `json:"sinceId"`
	UntilID   string                    `json:"untilId"`
	SinceDate *jsnum.Int                `json:"sinceDate"`
	UntilDate *jsnum.Int                `json:"untilDate"`
	// limit は listRelations が解決して埋める件数。
	limit int
	// userID は listRelations が解決して埋める対象の利用者の id。
	userID string
}

// Followers handles POST /api/users/followers.
func (h *Handler) Followers(c *echo.Context) error {
	return h.listRelations(c, true)
}

// Following handles POST /api/users/following.
func (h *Handler) Following(c *echo.Context) error {
	return h.listRelations(c, false)
}

// jsonNoSuchUserForRelations returns the NO_SUCH_USER error with the id
// upstream assigns to users/followers / users/following (別 id が振られている)。
//
// 本家のこのエラーは httpStatusCode を持たないので 400 (#3369)。404 を明示して
// いるのは users/show だけ。
func jsonNoSuchUserForRelations(c *echo.Context, followers bool) error {
	nsuID := "63e4aba4-4156-4e53-be25-c9559e42d71b" // users/following
	if followers {
		nsuID = "27fa5435-88ab-43de-9360-387de88727cd" // users/followers
	}
	return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER", "No such user.", nsuID))
}

func (h *Handler) listRelations(c *echo.Context, followers bool) error {
	var req FollowersRequest
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	viewer := middleware.GetUser(c)
	// userId のキーが無ければ username(+host) から解決する (upstream followers.ts:60-71、
	// #1547)。usernameLower + host で findOne。本家は `'userId' in ps` で分岐するので、
	// 空の userId を送ったら、username があっても userId の経路で引いて見つからない
	// (#3837。以前は空を欠けと同じに扱い、username の利用者の一覧を返していた)。
	switch {
	case req.UserID.Present && req.UserID.Value == nil:
		// userId: null は本家の paramDef を通り、本家は findOneBy({ id: null }) を引く。
		// 本家は TypeORM の invalidWhereValuesBehavior.null を 'ignore' にしている
		// (postgres.ts) ので条件が落ち、順序の決まらない任意の利用者に当たる。意味のある
		// 結果ではないので、見つからない扱いにする (#3837、docs/divergence/approximations.md)。
		return jsonNoSuchUserForRelations(c, followers)
	case req.UserID.Present:
		req.userID = *req.UserID.Value
	default:
		// 空の username は本家と同じく受け、該当する利用者がいないので
		// 下の NO_SUCH_USER になる (#3837)。欠けだけを拒否する。
		if req.Username == nil {
			return apierr.JSONInvalidParam(c)
		}
		// **DB だけを引く。** 本家 followers.ts / following.ts は usersRepository.findOneBy
		// だけで、未知の acct を WebFinger で取りに行かない (#3330)。以前は
		// ShowByUsername を使っていたので、未認証の POST 1 回ごとに未知のリモート
		// host への外向きリクエストとリモートの利用者の行の作成を起こせた (そのため
		// 匿名の visitor だけ host 指定を弾く gate を置いていたが、DB だけを引くなら
		// 外向きの通信は起きないので、本家と同じく gate も置かない)。
		// #2106 L10: Followers/Following も Show と同じく lookup 前に trim する。
		bundle, err := h.userService.ShowByUsernameDB(strings.ToLower(strings.TrimSpace(*req.Username)), req.Host)
		if err != nil || bundle == nil {
			// Show と同じく DB 障害は 500 に倒す (#2792 / #2996)。見つからなければ
			// 本家と同じ NO_SUCH_USER (endpoint ごとの id)。
			if err != nil && !errors.Is(err, user.ErrUserNotFound) {
				return apierr.JSONInternalError(c)
			}
			return jsonNoSuchUserForRelations(c, followers)
		}
		req.userID = bundle.User.ID
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	// collectFollowers / collectFollowing が req 経由で参照するので書き戻す。
	req.limit = limit

	if _, err := h.userService.ShowByID(req.userID); err != nil {
		// **DBの障害を「居ない」に丸めない** (#4577)。
		if !errors.Is(err, user.ErrUserNotFound) {
			return apierr.JSONInternalError(c)
		}
		return jsonNoSuchUserForRelations(c, followers)
	}
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	req.SinceID, req.UntilID = cursorSince, cursorUntil

	// followersVisibility / followingVisibility gate (#1461)。upstream
	// `users/followers.ts` / `users/following.ts` と同等に、target profile の
	// 設定で viewer を gate する。moderator は users/reactions 側と同じく
	// bypass 経路に乗せる (upstream: `!await roleService.isModerator(me)`)。
	// profile 行が無い (= 古いデータ / remote 未同期) 場合は upstream の
	// default 値 'public' を採用して素通りさせる。
	if denied, err := h.gateRelationVisibility(c, req.userID, viewer, followers); denied {
		return err
	}

	var (
		rows []relationItem
		err  error
	)
	if followers {
		rows, err = h.collectFollowers(c.Request().Context(), req, viewer)
	} else {
		rows, err = h.collectFollowing(c.Request().Context(), req, viewer)
	}
	if err != nil {
		return apierr.JSONInternalError(c)
	}

	return c.JSON(http.StatusOK, rows)
}

// gateRelationVisibility enforces the target user's followersVisibility /
// followingVisibility setting on users/followers and users/following (#1461).
// Returns (denied=true, response error) when the viewer must be blocked, or
// (denied=false, nil) when the request should proceed. followers=true gates
// the "followers" list (uses FollowersVisibility), followers=false gates the
// "following" list (uses FollowingVisibility).
func (h *Handler) gateRelationVisibility(c *echo.Context, targetID string, viewer *model.User, followers bool) (bool, error) {
	// upstream forbidden error UUID は endpoint ごとに別 (drop-in 互換維持)。
	forbiddenID := "f6cdb0df-c19f-ec5c-7dbb-0ba84a1f92ba" // users/following
	if followers {
		forbiddenID = "3c6a84db-d619-26af-ca14-06232a21df8a" // users/followers
	}
	deny := func() (bool, error) {
		return true, c.JSON(http.StatusBadRequest, apierr.Error("FORBIDDEN", "Forbidden.", forbiddenID))
	}

	vis := model.FollowingVisibilityPublic
	// **DB 障害を「公開」に倒さない。** err を捨てて nil で fall-through すると、
	// `followersVisibility: private` の利用者のフォロワー一覧が接続断のあいだ
	// 誰にでも読める (#2799)。同 function の `followingRepo.Exists` は既に
	// fail-closed なので、ここだけ向きが違っていた。
	profile, perr := h.userService.GetProfileErr(targetID)
	if perr != nil && !repository.IsNotFound(perr) {
		return true, apierr.JSONInternalError(c)
	}
	if profile != nil {
		if followers {
			vis = profile.FollowersVisibility
		} else {
			vis = profile.FollowingVisibility
		}
		if vis == "" {
			vis = model.FollowingVisibilityPublic
		}
	}
	if vis == model.FollowingVisibilityPublic {
		return false, nil
	}

	// self / moderator は常に bypass。upstream の
	// `me.id === user.id` / `roleService.isModerator(me)` 経路に対応。
	isSelf := viewer != nil && viewer.ID == targetID
	isMod := viewer != nil && h.moderatorChecker != nil && h.moderatorChecker.IsModerator(viewer.ID)
	if isSelf || isMod {
		return false, nil
	}

	switch vis {
	case model.FollowingVisibilityPrivate:
		return deny()
	case model.FollowingVisibilityFollowers:
		if viewer == nil || h.followingRepo == nil {
			return deny()
		}
		ok, err := h.followingRepo.Exists(viewer.ID, targetID)
		if err != nil {
			return true, apierr.JSONInternalError(c)
		}
		if !ok {
			return deny()
		}
	}
	return false, nil
}

// relationItem is one entry of users/followers and users/following: upstream
// FollowingEntityService.pack with populateFollower (followers) or
// populateFollowee (following). Follower / Followee are any because the
// viewer's own entry is MeDetailed (upstream pack returns MeDetailed when
// isMe).
type relationItem struct {
	ID string `json:"id"`
	// CreatedAt は misskey_dart の Following.fromJson が非null String として
	// cast するため必須 (#1243)。following row の ID (aidx) から復元する。
	CreatedAt  string `json:"createdAt"`
	FolloweeID string `json:"followeeId"`
	FollowerID string `json:"followerId"`
	Followee   any    `json:"followee,omitempty"`
	Follower   any    `json:"follower,omitempty"`
}

func (h *Handler) collectFollowers(ctx context.Context, req FollowersRequest, viewer *model.User) ([]relationItem, error) {
	rows, err := h.followingService.ListReceivedFollowing(req.userID, req.SinceID, req.UntilID, req.limit, 0)
	if err != nil {
		return nil, err
	}
	return h.packRelationItems(ctx, rows, true, viewer)
}

func (h *Handler) collectFollowing(ctx context.Context, req FollowersRequest, viewer *model.User) ([]relationItem, error) {
	rows, err := h.followingService.ListSentFollowing(req.userID, req.SinceID, req.UntilID, req.limit, 0)
	if err != nil {
		return nil, err
	}
	return h.packRelationItems(ctx, rows, false, viewer)
}

// packRelationItems builds the response of users/followers (followers=true,
// the follower side is populated) and users/following (followers=false, the
// followee side), the way upstream FollowingEntityService.packMany does: the
// populated users are packed together through packMany(users, me,
// {schema: 'UserDetailedNotMe'}) and the viewer's own entry is MeDetailed.
//
// 利用者の組み立ては一覧共通の DetailedMany に任せる (#3330)。以前は handler
// が PackUserDetailed から自前で組んでいたので、notify / withReplies / memo と、
// モデレーター向けの moderationNote・2FA の項目を欠き、閲覧者自身も MeDetailed
// にならなかった。関係・ピン留め・移行先・instance・絵文字はまとめて引くので、
// 行数に比例して問い合わせは増えない。
//
// **cursor (sinceId/untilId) はここでは見ない。** collect 側が SQL に渡している。
// ここで掛ける形に戻すと、LIMIT のあとに捨てることになり 2 ページ目が空になる
// (#2711)。
//
// 相手の利用者を読めなければ error を返す (呼び元が 500 にする)。相手の行が
// 無い following の行は、本家の innerJoinAndSelect と同じく応答から落とす。
// frontend の follow-list は follower / followee を非 null として描くので、
// 相手の欠けた要素を返すと一覧ごと描画が落ちる。
func (h *Handler) packRelationItems(
	ctx context.Context,
	rows []*model.Following,
	followers bool,
	viewer *model.User,
) ([]relationItem, error) {
	target := func(f *model.Following) string {
		if followers {
			return f.FollowerID
		}
		return f.FolloweeID
	}
	ids := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, f := range rows {
		uid := target(f)
		if _, ok := seen[uid]; ok || uid == "" {
			continue
		}
		seen[uid] = struct{}{}
		ids = append(ids, uid)
	}

	var (
		users    []*model.User
		profiles map[string]*model.UserProfile
	)
	if len(ids) > 0 {
		bundles, err := h.userService.ShowManyByIDs(ids)
		if err != nil {
			return nil, fmt.Errorf("load related users: %w", err)
		}
		users = make([]*model.User, 0, len(bundles))
		profiles = make(map[string]*model.UserProfile, len(bundles))
		for _, b := range bundles {
			if b == nil || b.User == nil {
				continue
			}
			users = append(users, b.User)
			if b.Profile != nil {
				profiles[b.User.ID] = b.Profile
			}
		}
	}
	packed := h.packDetailedMany(ctx, viewer, users, profiles)
	h.overrideRemoteStats(ctx, viewer, users, packed)

	byID := make(map[string]any, len(users))
	for i, u := range users {
		byID[u.ID] = h.selfPacker.Pack(ctx, packed[i], u, profiles[u.ID], viewer)
	}
	out := make([]relationItem, 0, len(rows))
	for _, f := range rows {
		item := relationItem{ID: f.ID, FollowerID: f.FollowerID, FolloweeID: f.FolloweeID}
		if t, err := h.idGen.ParseTime(f.ID); err == nil {
			item.CreatedAt = t.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		d, ok := byID[target(f)]
		if !ok {
			continue
		}
		if followers {
			item.Follower = d
		} else {
			item.Followee = d
		}
		out = append(out, item)
	}
	return out, nil
}

// overrideRemoteStats replaces notesCount / followersCount / followingCount of
// the remote users of a list with the values their origin server reports
// (#1146), then re-applies the count visibility gate.
//
// mk-go 独自 (docs/divergence/federation.md の RemoteStatsFetcher)。DetailedMany が掛けた
// カウントのゲートは元の値に対するものなので、差し替えた値に掛け直す。
func (h *Handler) overrideRemoteStats(ctx context.Context, viewer *model.User, users []*model.User, packed []entity.UserDetailed) {
	stats := h.batchRemoteStatsOverride(ctx, users)
	if len(stats) == 0 {
		return
	}
	iAmModerator := viewer != nil && h.moderatorChecker != nil && h.moderatorChecker.IsModerator(viewer.ID)
	for i, u := range users {
		s := stats[u.ID]
		if s == nil {
			continue
		}
		d := &packed[i]
		d.NotesCount = s.NotesCount
		entity.OverrideRemoteCounts(d, s.FollowersCount, s.FollowingCount)
		isMe := viewer != nil && viewer.ID == u.ID
		isFollowing := d.IsFollowing != nil && *d.IsFollowing
		entity.GateCountVisibility(d, isMe, iAmModerator, isFollowing)
	}
}

// remoteStatsSingleTimeout caps the time users/show waits for the counts of
// one remote user. それ以外の中身は DB にあるので、遅い相手のために画面を
// 待たせない (#4557)。
const remoteStatsSingleTimeout = 2 * time.Second

// remoteStatsBatchTimeout caps the wall-clock time the list response will
// wait for remote `/api/users/show` Fetches. fetcher が独自の HTTP timeout
// (= safehttp 経由で 10-30s) を持つが、複数 remote host のうち 1 host が
// 遅い場合に list 全体の tail latency が悪化する。本 timeout でその上限を
// 5s に縮め、slow host があれば silent fallback (local count) を維持する
// (#1146 #1)。値は典型 list (limit=20) の cold cache 想定で「20 host の
// HTTPS RTT が並列で 5s 以内に揃う」前提。
const remoteStatsBatchTimeout = 5 * time.Second

// batchRemoteStatsOverride fans out RemoteStatsFetcher.Fetch goroutines for
// every remote user in users and returns the resulting stats keyed by
// user ID. Local users (host == nil) are skipped. fetcher が未配線 / list
// に remote user 0 件なら nil を返して caller が override loop を skip できる
// (#1146)。
//
// 並列化の妥当性: 各 Fetch は HTTP I/O bound (~500ms RTT) で CPU は遊んで
// いるので、20-100 件並列でも runtime コストは無視可能。同じ (host, username)
// に対する concurrent call は fetcher 内部の singleflight.Group で 1 HTTP に
// dedup される。
//
// ctx propagation: 上位 request ctx に `remoteStatsBatchTimeout` の deadline
// を被せた派生 ctx を全 goroutine に渡し、deadline 超過 / client abort
// どちらでも Fetch は即時 return する。取得そのものは fetcher の中で続き、
// キャッシュに入る (#4557) (= 取りこぼした user は silent fallback で local count 維持)。
func (h *Handler) batchRemoteStatsOverride(ctx context.Context, users []*model.User) map[string]*RemoteUserStatsView {
	if h.remoteStatsFetcher == nil || len(users) == 0 {
		return nil
	}
	type job struct {
		userID, host, username string
	}
	jobs := make([]job, 0, len(users))
	for _, u := range users {
		if u.Host == nil || *u.Host == "" {
			continue
		}
		jobs = append(jobs, job{userID: u.ID, host: *u.Host, username: u.Username})
	}
	if len(jobs) == 0 {
		return nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, remoteStatsBatchTimeout)
	defer cancel()
	out := make(map[string]*RemoteUserStatsView, len(jobs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(len(jobs))
	for _, j := range jobs {
		go func(j job) {
			defer wg.Done()
			stats := h.remoteStatsFetcher.Fetch(fetchCtx, j.host, j.username)
			if stats == nil {
				return
			}
			mu.Lock()
			out[j.userID] = stats
			mu.Unlock()
		}(j)
	}
	wg.Wait()
	return out
}

// FillDetailedExtras fills the UserDetailed parts that need the users/show
// dependencies: movedTo / alsoKnownAs (local lookup only) and pinnedNoteIds /
// pinnedNotes / pinnedPageId / pinnedPage gated by viewer. It satisfies
// userpack.DetailExtras so the follow stream / webhook bodies and
// blocking/create・delete carry the same values as users/show.
func (h *Handler) FillDetailedExtras(ctx context.Context, viewer, u *model.User, profile *model.UserProfile, d *entity.UserDetailed) {
	h.fillExtras(ctx, viewer, []userpack.DetailTarget{{User: u, Profile: profile, Detailed: d}}, true)
}

// fillPinned populates PinnedNoteIDs / PinnedNotes / PinnedPageID / PinnedPage
// on the passed UserDetailed for users/show (single pack). viewer may be nil.
//
// viewer は pinned note の myReaction を埋めるために fieldRes.Apply に流す (#426)。
// 匿名の閲覧者にもピン留めを返す (本家の単体の pack と同じ)。
func (h *Handler) fillPinned(ctx context.Context, viewer *model.User, u *model.User, profile *model.UserProfile, detailed *entity.UserDetailed) {
	targets := []userpack.DetailTarget{{User: u, Profile: profile, Detailed: detailed}}
	h.fillPinnedNotes(ctx, viewer, targets)
	h.fillPinnedPages(viewer, targets)
}

// pinnedPageVisibleTo reports whether viewer may read the pinned page body.
//
// **`pages/show` は拒否するのに `users/show` は本文を渡していた。**
// 同じ関数の 14 行上ではピン留めノートに可視性ゲートを掛けているのに、Page 側の
// 枝には viewer への参照が 1 つも無く、`content` (ブロックツリー全体) / `script` /
// `title` / `summary` / `variables` がそのまま出ていた。Page は
// `pages/create` が `visibility` を受け、`i/update` の `pinnedPageId` も
// 所有者しか見ないので、前提を作るのは容易。
//
// upstream も `pages/show` にゲートが無いので `両方` に当たるが、mk-go は
// `pages/show` 側だけ厳しくしてあり、**同じサーバーが片方で「無い」と言い
// ながらもう片方で本文を渡す**状態だった。安全側 (mk-go の厳しい方) に揃える。
func pinnedPageVisibleTo(p *model.Page, viewer *model.User) bool {
	if p == nil {
		return false
	}
	if p.Visibility == "" || p.Visibility == model.PageVisibilityPublic {
		return true
	}
	// 非公開の Page は本人にだけ返す (`pages/show` の core service と同じ判定)。
	return viewer != nil && viewer.ID == p.UserID
}

// SetRelationCache wires the per-user relation cache used by the mute / block
// filter (#3607). nil keeps reading the repositories.
func (h *Handler) SetRelationCache(rc *repository.RelationCache) {
	h.relationCache = rc
}

// isModerator reports whether viewer is a moderator. Anonymous viewers and an
// unwired checker are not.
func (h *Handler) isModerator(viewer *model.User) bool {
	return viewer != nil && h.moderatorChecker != nil && h.moderatorChecker.IsModerator(viewer.ID)
}

// hidesDeletedUser reports whether target is a local user who deleted their
// account and viewer is not a moderator (#3207 / #4385). Their notes, pages and
// gallery posts are kept but shown only to moderators.
func (h *Handler) hidesDeletedUser(viewer, target *model.User) bool {
	if !notesfilter.IsDeletedLocalAuthor(target) {
		return false
	}
	return !h.isModerator(viewer)
}
