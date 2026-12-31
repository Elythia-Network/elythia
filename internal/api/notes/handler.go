package notes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/notehide"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/bgwork"
	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/core/poll"
	"github.com/elythia-network/elythia/internal/core/reaction"
	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/core/search"
	"github.com/elythia-network/elythia/internal/core/timeline"
	"github.com/elythia-network/elythia/internal/core/translate"
	"github.com/elythia-network/elythia/internal/core/ugcvisibility"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/jsstr"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
)

// Handler handles note-related API endpoints.
type Handler struct {
	// noteDelivery は notes/create の pluginOptions を受け取るプラグイン
	// (#4199)。nil なら pluginOptions の項目は全部 400 になる。
	noteDelivery *notedelivery.Registry
	// background は片付けを走らせる世代のグループ (#3661、#4202)。
	background      *bgwork.Group
	noteRepo        repository.NoteRepository
	piningRepo      repository.UserNotePiningRepository
	createService   *note.CreateService
	deleteService   *note.DeleteService
	queryService    *note.QueryService
	timelineService *timeline.Service
	reactionService *reaction.Service
	pollService     *poll.Service
	searchService   *search.Service
	idGen           id.Generator
	favoriteRepo    repository.NoteFavoriteRepository
	// materializer はリレー由来で DB に無いノートを昇格させる (#2332)。
	// note_favorite.noteId が note への外部キーなので、行が無いと INSERT が
	// 失敗する。favorite には core service が無く、この handler が FK 行を
	// 書いているためここが差し込み口になる。
	materializer NoteMaterializer
	// driveFileRepo は下書きの添付の所有権検査と、下書きの応答の添付の解決に使う。nil だと
	// 下書きの添付で他人の drive ファイル ID を指定でき (`handler_drafts.go` の所有権検査が
	// nil で true を返す)、下書きの files も空になる。投稿の添付の解決は noteFieldResolver が
	// 行う (#4044)。下書きから note への昇格は
	// `note.CreateService` の driveFileRepo の checkFileIDs を通るので、他人の
	// ファイルの実体までは出ない (#2708)。
	driveFileRepo repository.DriveFileRepository
	// noteFieldResolver は、包んだ投稿の添付ファイル・閲覧者のリアクション・投票・
	// チャンネルを埋める。router が作る共通の resolver を受け取り、自前では作らない。
	// 以前はここで repository から作り直しており、共通の resolver にだけ付けた投票の
	// lookup が抜けて、notes/show などが投票した本人にも isVoted: false を返した (#4044)。
	noteFieldResolver *entity.NoteFieldResolver
	draftRepo         repository.NoteDraftRepository
	pollRepo          repository.PollRepository
	threadMutingRepo  repository.NoteThreadMutingRepository
	channelRepo       repository.ChannelRepository
	// channelMutingRepo は閲覧者がミュートしたチャンネルの投稿を除く。nil だと
	// チャンネルミュートが**一切**効かない。別ソースが無いので in-memory・SQL
	// (`TimelineFilter.MutedChannelIDs`)・user-list timeline・HTL の followed-channel
	// 差し引きの全経路が死ぬ (#2708)。
	channelMutingRepo repository.ChannelMutingRepository
	// channelFollowingRepo は home timeline で follow 中 channel の note を
	// 含めるため、viewer の followed channel id を引くのに使う (#1686)。
	// 未配線時は home に followed channel note を含めない (= channelId IS NULL のみ)。
	channelFollowingRepo repository.ChannelFollowingRepository
	// userFollowingRepo は HTL の「返信先が followers 限定の投稿」ガードに使う。
	// upstream timeline.ts は取得側の noteFilter で followings を参照する。
	// nil ならガードをスキップし、followers 限定投稿への返信が非フォロワーの
	// HTL / STL に出る (#2708)。
	userFollowingRepo repository.FollowingRepository
	// mutingRepo は閲覧者がミュートした利用者の投稿を除く (upstream Misskey TS の
	// muting JOIN と同 semantics、#874)。nil だと post-fetch filter のミュート集合と、
	// `notes/polls/recommendation` が SQL へ渡す除外集合が空になる。timeline の SQL 側は
	// `UseMutingSubquery` が別に効くので残る (#2708)。
	mutingRepo repository.MutingRepository
	// renoteMutingRepo は閲覧者が renote ミュートした利用者の pure renote を除く
	// (#903、upstream の generateMutedUserRelatedRenotesQuery と同 semantics)。nil だと
	// `loadRenoteMutedUserIDs` が nil を返し、renote ミュートが read 時に一切効かない
	// (#2709 review)。
	renoteMutingRepo repository.RenoteMutingRepository
	// blockingRepo は notes/children・replies・renotes の list 応答で被block /
	// mute / instance-mute filter を適用するのに使う (#1554、upstream
	// generateBaseNoteFilteringQuery 相当)。nil だとブロック / ミュート / チャンネル
	// ミュートの post-fetch filter が丸ごと skip される (`applyMuteBlock` は
	// `blockingRepo != nil` で全体を gate している。#2708)。
	blockingRepo repository.BlockingRepository
	// relationCache は閲覧者のミュート・ブロック・フォローの一覧を、
	// 要求をまたいで持つ (#3607)。nil なら repository から読む。
	relationCache *repository.RelationCache
	instanceRepo  repository.InstanceRepository
	// metaRepo は list endpoint の blocked-host filter で meta.blockedHosts を
	// 引く (#1783、upstream generateBlockedHostQueryForNote)。nil だと blocked-host
	// filter を skip し、blocked-host の note が post-fetch 経路で漏れる (#2708)。
	//
	// 上の driveFileRepo・channelMutingRepo・userFollowingRepo・mutingRepo・
	// renoteMutingRepo・blockingRepo と、この metaRepo の 7 つは、以前は setter で
	// 入れて起動時に検査していた (#2708、#2709 review) が、#3831 で構築子の必須の
	// 引数にした。
	metaRepo                repository.MetaRepository
	emojiRepo               repository.EmojiRepository
	userRepo                repository.UserRepository
	localFederationObserver activitypub.LocalFederationObserver
	userListRepo            repository.UserListRepository
	// clipRepo / clipNoteRepo / clipFavoriteRepo は notes/clips で「この note を
	// 含む public clip」を Clip entity として返すのに使う (#1554)。未配線時は
	// 空配列 fallback (旧 stub 互換)。
	clipRepo         repository.ClipRepository
	clipNoteRepo     repository.ClipNoteRepository
	clipFavoriteRepo repository.ClipFavoriteRepository
	moderatorChecker ModeratorChecker
	// achievementGranter は notes/favorites/create で local note 著者に
	// myNoteFavorited1 を付与するのに使う (#1762)。未配線時は付与しない。
	achievementGranter AchievementGranter
	bufReader          entity.BufferedReactionsReader
	// ugcVisibilityFn returns meta.ugcVisibilityForVisitor, which controls what
	// unauthenticated visitors can see: "all", "local" or "none". nil and ""
	// mean "all".
	//
	// **毎回読む。** 起動時に文字列を焼き込むと、運営者が管理画面で締めても
	// プロセスを再起動するまで反映されない。`/api/meta` と管理画面は新しい値を
	// 返し、robots.txt と SSR も毎回 meta を読むので「ブラウザで見ると効いて
	// いる」ように見えるのに、API は匿名に本文を返し続ける。
	//
	// nil か空文字だと、匿名 visitor への露出を `ugcVisibilityForVisitor` で gate
	// できない (空文字は "none" でも "local" でもないので素通し)。列は
	// `NOT NULL DEFAULT 'local'` なので、空になるのは配線が漏れたときだけ。以前は
	// setter で入れて起動時に検査していた (#2708) が、#3831 で構築子の必須の引数にした。
	ugcVisibilityFn func() string
	translator      translate.Translator
	// policyProvider は LocalTimeline / GlobalTimeline / HybridTimeline で
	// ltlAvailable / gtlAvailable policy を gate するために使う (#1026)。
	// 匿名 viewer (userID="") に対しても base policies を返す upstream 互換
	// semantics で、middleware ではなく handler 内で gate する。
	//
	// nil だと timeline の可視性 gate (`timelineAvailable`) に加え、
	// `canSearchNotes` (`handler.go`)・`canUseTranslator` (`handler_extra.go`)・
	// `noteDraftLimit` / `scheduledNoteLimit` (`handler_drafts.go`) も同時に素通しになる。
	// 以前は setter で入れて起動時に検査していた (#2683) が、#3831 で構築子の必須の引数にした。
	policyProvider role.PolicyProvider
	// scheduledNoteEnqueuer は drafts/create で `isActuallyScheduled=true`
	// の draft を delayed queue に enqueue するための narrow interface (#1040)。
	// nil 時は enqueue を skip する (= test fixture / queue 未配線パス互換)。
	scheduledNoteEnqueuer ScheduledNoteEnqueuer
	// timelineCache は config flag enableTimelineCache (MK_ENABLETIMELINECACHE)
	// 有効時のみ non-nil。first-page timeline 応答を per-viewer で短期キャッシュする。
	timelineCache *TimelineJSONCache
	// featuredRanking は notes/featured の engagement ランキング (#1687)。nil 時
	// (= 未配線 / test) は SQL count-DESC fallback を使う。
	featuredRanking FeaturedRankingReader
	// featuredGlobalCache は global ranking の 30分 in-memory cache
	// (upstream featured.ts の globalNotesRankingCache)。channel ranking は cache
	// しない (channel ごとなので)。
	featuredGlobalCache FeaturedRankingCache
	// noteHider applies the per-viewer hideNote gate to the notes this handler
	// packs (#3786). nil だと匿名の閲覧者に ugcVisibilityForVisitor が効かない
	// (fail-open)。以前は setter で入れて起動時に検査していたが、#3831 で構築子の
	// 必須の引数にした。
	noteHider *notehide.Hider
	// entityPacker は投稿を包むときの依存 (role 由来の値、メディアのプロキシ等) を
	// 持つ (#3790)。mediaURL を持たない Packer だと、リモートのメディアの URL を生の
	// まま返し、閲覧者の IP がリモートへ漏れる。#3831 で構築子の必須の引数にした。
	// Packer の mediaURL は #3834 から entity.NewPacker の必須の引数で、組み立てた
	// Packer が持つことは server の TestBuiltHandlersHaveNoNilDependencies が見る。
	entityPacker *entity.Packer
}

func (h *Handler) SetLocalFederationObserver(observer activitypub.LocalFederationObserver) {
	h.localFederationObserver = observer
}

// gateRemoteNoteAction reports whether user may act on noteID. It writes the
// error response and returns false when the account does not federate and the
// note is remote.
func (h *Handler) gateRemoteNoteAction(c *echo.Context, user *model.User, noteID string) bool {
	if h.localFederationObserver == nil || user == nil || !user.IsLocal() || h.noteRepo == nil {
		return true
	}
	// 連合できるアカウントは、どのサーバーのノートにも操作できる。ノートを読むのは、
	// できないアカウントで相手がリモートかを確かめるときだけにする。
	if h.localFederationObserver.IsExternallyAvailable(user) {
		return true
	}
	n, err := h.noteRepo.FindByID(noteID)
	if err != nil {
		if repository.IsNotFound(err) {
			return true
		}
		_ = apierr.JSONInternalError(c)
		return false
	}
	if n == nil || n.UserHost == nil || *n.UserHost == "" {
		return true
	}
	_ = c.JSON(http.StatusBadRequest, apierr.Error("FEDERATION_DISABLED", "This account cannot perform remote actions.", "abdc2832-1f6d-4a33-8a10-b5731ca33884"))
	return false
}

// SetNoteDeliveryRules wires the plugins that receive notes/create
// pluginOptions (#4199).
func (h *Handler) SetNoteDeliveryRules(r *notedelivery.Registry) {
	h.noteDelivery = r
}

// forgetUnfederatedNote tells the NoteDelivery plugins to drop the conditions
// they stored for noteID when the note was not stored (#4202).
//
// **保存に失敗したかは、エラーではなくDBの primary で確かめる。** COMMIT が
// 通った後に接続が切れると、行があるのに失敗が返りうる。その行はAPで照会されうるので、条件を
// 消すと、絞ったつもりのノートが誰にでも見えるようになる。行があるか確かめられ
// ないとき (DBの障害) も消さない。
//
// **保存したノートは、localOnly でも条件を残す。** 連合はしないが、`/notes/:id`を
// Webページとして取られたときのOGPを隠すのに条件を使う (ssr_meta.go)。
//
// プラグインは世代のグループの goroutine で呼ぶ (同時に走る数には上限がある)。
// Prepareが期限切れで失敗したときに、止まっているプラグインをもう一度待つと、
// エラーの応答がさらに遅れる。IDは使い回さないので、片付けは急がなくてよい。
func (h *Handler) forgetUnfederatedNote(noteID string, createErr error) {
	if createErr == nil || h.noteRepo == nil {
		return
	}
	// primary を読む。レプリカは複製前の行を取りこぼすので、保存の後で失敗した
	// ノートを「無い」と取り違え、条件を消してしまう (repository の規約、#4202)。
	ids, err := h.noteRepo.ExistingNoteIDsOnPrimary([]string{noteID})
	if err != nil || len(ids) > 0 {
		return
	}
	h.noteDelivery.ForgetNotesInBackground(h.background, []string{noteID})
}

// SetBackground wires the group of the server generation (#3661) that runs
// the cleanup of forgetUnfederatedNote, so stopping the generation waits for
// it. nil runs plain goroutines.
func (h *Handler) SetBackground(g *bgwork.Group) {
	h.background = g
}

// SetPiningRepo wires the repository used to verify that a notes/show target
// is still pinned at request time.
func (h *Handler) SetPiningRepo(r repository.UserNotePiningRepository) {
	h.piningRepo = r
}

// FeaturedRankingReader reads the engagement ranking for notes/featured (#1687).
// 循環依存回避のため narrow interface (実装は core/featured.Service)。
type FeaturedRankingReader interface {
	GetGlobalNotesRanking(ctx context.Context, threshold int) ([]string, error)
	GetInChannelNotesRanking(ctx context.Context, channelID string, threshold int) ([]string, error)
}

// FeaturedRankingCache holds the 30-min global ranking cache.
type FeaturedRankingCache struct {
	mu        sync.Mutex
	ids       []string
	fetchedAt time.Time
}

// DropLocal drops the cached global ranking held by this process (#3736).
// 読み込みの間も mu を握るので (cachedGlobalRanking)、捨てる前に始まった読み込みは
// 待ってから捨てる。
func (c *FeaturedRankingCache) DropLocal() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids = nil
	c.fetchedAt = time.Time{}
}

// FeaturedRankingCache returns the cache of the global featured ranking, for
// the server's cache list (#3736).
func (h *Handler) FeaturedRankingCache() *FeaturedRankingCache {
	return &h.featuredGlobalCache
}

// TimelineJSONCache returns the first-page timeline response cache, or nil
// when EnableTimelineJSONCache was not called (#3736).
func (h *Handler) TimelineJSONCache() *TimelineJSONCache {
	return h.timelineCache
}

// SetFeaturedRanking wires the engagement ranking reader so notes/featured uses
// it (#1687). nil 注入時は SQL count-DESC fallback。
func (h *Handler) SetFeaturedRanking(r FeaturedRankingReader) {
	h.featuredRanking = r
}

// EnableTimelineJSONCache turns on the first-page timeline response cache with
// the given TTL. config flag enableTimelineCache (MK_ENABLETIMELINECACHE) 経由で
// server 配線から呼ぶ。
func (h *Handler) EnableTimelineJSONCache(ttl time.Duration) {
	h.timelineCache = newTimelineJSONCache(ttl)
}

// ScheduledNoteEnqueuer abstracts the delayed enqueue path used by
// drafts/create. Implemented by *queue.Client (= EnqueuePostScheduledNote)。
type ScheduledNoteEnqueuer interface {
	EnqueuePostScheduledNote(payload queue.PostScheduledNotePayload, opts ...driver.EnqueueOption) error
	ClearScheduledNote(ctx context.Context, draftID string, before time.Time) error
}

// SetScheduledNoteEnqueuer wires a delayed queue client used by drafts/create
// when the request asks for a scheduled publish (#1040). nil disables the
// enqueue path (= test fixture / unwired)。
func (h *Handler) SetScheduledNoteEnqueuer(e ScheduledNoteEnqueuer) {
	h.scheduledNoteEnqueuer = e
}

// SetChannelFollowingRepo attaches a ChannelFollowingRepository so the home
// timeline includes notes from channels the viewer follows (#1686).
func (h *Handler) SetChannelFollowingRepo(r repository.ChannelFollowingRepository) {
	h.channelFollowingRepo = r
}

// SetTranslator attaches the translator for /api/notes/translate. A translator
// that returns translate.ErrNotConfigured makes the endpoint answer UNAVAILABLE.
func (h *Handler) SetTranslator(t translate.Translator) {
	h.translator = t
}

// ugcVisibilityNow resolves the current policy. It returns "" (= "all") when
// no lookup is wired.
func (h *Handler) ugcVisibilityNow() string {
	if h.ugcVisibilityFn != nil {
		return h.ugcVisibilityFn()
	}
	return ""
}

// visitorHidesAll reports whether viewer is an anonymous visitor who must get
// no content at all under meta.ugcVisibilityForVisitor=none. Mirrors
// upstream's `me == null && ugcVisibilityForVisitor === 'none'` checks and the
// `1=0` that generateVisibilityQuery adds for visitors.
func (h *Handler) visitorHidesAll(viewer *model.User) bool {
	return viewer == nil && ugcvisibility.HidesAll(h.ugcVisibilityNow())
}

// filterVisitorUGC drops notes an anonymous visitor must not see under
// meta.ugcVisibilityForVisitor (`none` → all, `local` → notes whose own author
// is remote). Signed-in viewers get notes unchanged. Mirrors upstream
// QueryService.generateUgcVisibilityQueryForVisitor for paths that are
// filtered after fetching.
func (h *Handler) filterVisitorUGC(viewer *model.User, notes []*model.Note) []*model.Note {
	if viewer != nil {
		return notes
	}
	policy := h.ugcVisibilityNow()
	if !ugcvisibility.HidesAll(policy) && policy != ugcvisibility.Local {
		return notes
	}
	out := make([]*model.Note, 0, len(notes))
	for _, n := range notes {
		if !ugcvisibility.HidesNote(policy, n.UserHost) {
			out = append(out, n)
		}
	}
	return out
}

// ModeratorChecker reports whether a user holds moderator / administrator
// privileges. core/role.Service implements it. Used by notes/delete to let a
// moderator delete other users' notes (#1538).
type ModeratorChecker interface {
	IsModerator(userID string) bool
}

// SetModeratorChecker wires the moderator check used by notes/delete.
func (h *Handler) SetModeratorChecker(m ModeratorChecker) {
	h.moderatorChecker = m
}

// AchievementGranter unlocks a server-side achievement for a user. core/achievement.Service
// implements it. Used by notes/favorites/create to grant myNoteFavorited1 (#1762).
type AchievementGranter interface {
	Grant(ctx context.Context, userID, name string) (bool, error)
}

// SetAchievementGranter wires the achievement grant service. When unset,
// favorite-driven achievements are simply not granted (degrade).
func (h *Handler) SetAchievementGranter(g AchievementGranter) {
	h.achievementGranter = g
}

// SetPollRepo attaches a PollRepository used by notes/polls/recommendation (#1538).
func (h *Handler) SetPollRepo(r repository.PollRepository) {
	h.pollRepo = r
}

// SetChannelRepo attaches a ChannelRepository for the channel checks and the
// channel summary of note drafts.
func (h *Handler) SetChannelRepo(r repository.ChannelRepository) {
	h.channelRepo = r
}

// SetInstanceRepo attaches an InstanceRepository so remote user embeds in
// note responses get their `instance` field populated (#277).
func (h *Handler) SetInstanceRepo(r repository.InstanceRepository) {
	h.instanceRepo = r
}

// SetEmojiRepo attaches an EmojiRepository so custom emoji shortcodes in
// note text and user displayNames get resolved to URLs (#330).
func (h *Handler) SetEmojiRepo(r repository.EmojiRepository) {
	h.emojiRepo = r
}

// SetReactionReader wires a BufferedReactionsReader so PackNote / PackNotes
// can merge in-flight buffered reaction deltas (#647)。enableReactionsBuffering
// が無効なら nil でも構わない。
func (h *Handler) SetReactionReader(r entity.BufferedReactionsReader) {
	h.bufReader = r
}

func (h *Handler) reactionReader() entity.BufferedReactionsReader {
	return h.bufReader
}

// SetUserRepo attaches a UserRepository for the viewer's mute settings
// (hardMutedWords and the mute / block sets) and for looking up clip owners and
// note authors.
func (h *Handler) SetUserRepo(r repository.UserRepository) {
	h.userRepo = r
}

// SetUserListRepo attaches a UserListRepository for user-list-timeline.
func (h *Handler) SetUserListRepo(r repository.UserListRepository) {
	h.userListRepo = r
}

// instanceLookup returns the repository as an entity.InstanceLookup, or nil
// when no repo has been wired. Narrowing to the entity interface keeps the
// packer independent from repository details.
func (h *Handler) instanceLookup() entity.InstanceLookup {
	if h.instanceRepo == nil {
		return nil
	}
	return h.instanceRepo
}

// emojiLookup returns the repository as an entity.EmojiLookup, or nil when
// no repo has been wired.
func (h *Handler) emojiLookup() entity.EmojiLookup {
	if h.emojiRepo == nil {
		return nil
	}
	return h.emojiRepo
}

// NewHandler creates a new notes Handler.
// queryService/timelineService/reactionService/pollService/searchService が
// nil の場合、それぞれの依存に対応するエンドポイントは利用不可となる
// (テストで一部だけ初期化する用途を許容する)。
//
// noteHider, entityPacker, policyProvider and ugcVisibility gate what a
// viewer may see. ugcVisibility is called on every request, so a change in
// the admin panel takes effect without a restart. noteFieldResolver fills the
// attached files, the viewer's reaction and poll votes, and the channel of the
// packed notes; pass the resolver shared by the other handlers. The
// repositories from driveFileRepo to userFollowingRepo back the per-viewer
// filters (blocked hosts, blocks, mutes, renote mutes, channel mutes and the
// followers-only reply guard) and the draft attachments (their ownership check
// and their files in draft responses).
func NewHandler(
	noteRepo repository.NoteRepository,
	createService *note.CreateService,
	deleteService *note.DeleteService,
	queryService *note.QueryService,
	timelineService *timeline.Service,
	reactionService *reaction.Service,
	pollService *poll.Service,
	searchService *search.Service,
	idGen id.Generator,
	noteHider *notehide.Hider,
	entityPacker *entity.Packer,
	noteFieldResolver *entity.NoteFieldResolver,
	policyProvider role.PolicyProvider,
	ugcVisibility func() string,
	driveFileRepo repository.DriveFileRepository,
	metaRepo repository.MetaRepository,
	blockingRepo repository.BlockingRepository,
	mutingRepo repository.MutingRepository,
	renoteMutingRepo repository.RenoteMutingRepository,
	channelMutingRepo repository.ChannelMutingRepository,
	userFollowingRepo repository.FollowingRepository,
) *Handler {
	// 入れ忘れると黙って劣化する依存は、構築子の必須の引数で受ける (#3831)。以前は
	// setter で後から入れ、recordCriticalWiring が起動時に入れ忘れを見ていた。
	// nil は渡せるので、本番の組み立てで nil が残らないことは internal/server の
	// TestBuiltHandlersHaveNoNilDependencies が見る。
	return &Handler{
		noteRepo:        noteRepo,
		createService:   createService,
		deleteService:   deleteService,
		queryService:    queryService,
		timelineService: timelineService,
		reactionService: reactionService,
		pollService:     pollService,
		searchService:   searchService,
		idGen:           idGen,
		noteHider:       noteHider,
		entityPacker:    entityPacker,
		policyProvider:  policyProvider,
		ugcVisibilityFn: ugcVisibility,

		noteFieldResolver: noteFieldResolver,

		driveFileRepo:     driveFileRepo,
		metaRepo:          metaRepo,
		blockingRepo:      blockingRepo,
		mutingRepo:        mutingRepo,
		renoteMutingRepo:  renoteMutingRepo,
		channelMutingRepo: channelMutingRepo,
		userFollowingRepo: userFollowingRepo,
	}
}

// CreateRequest is the request body for notes/create.
type CreateRequest struct {
	Visibility         string   `json:"visibility"`
	VisibleUserIDs     []string `json:"visibleUserIds"`
	CW                 *string  `json:"cw"`
	Text               *string  `json:"text"`
	LocalOnly          bool     `json:"localOnly"`
	ReactionAcceptance *string  `json:"reactionAcceptance"`
	FileIDs            []string `json:"fileIds"`
	// MediaIDs は fileIds の別名 (upstream は fileIds ?? mediaIds、#1538)。
	MediaIDs  []string     `json:"mediaIds"`
	ReplyID   *string      `json:"replyId"`
	RenoteID  *string      `json:"renoteId"`
	ChannelID *string      `json:"channelId"`
	Poll      *PollRequest `json:"poll"`
	// noExtract* は mention/hashtag/emoji の自動抽出を抑止する (#1538)。
	NoExtractMentions bool `json:"noExtractMentions"`
	NoExtractHashtags bool `json:"noExtractHashtags"`
	NoExtractEmojis   bool `json:"noExtractEmojis"`
	// PluginOptions is an Elythia extension (#4199): each entry
	// is handed, unread, to the plugin it names (plugin.NoteDeliveryRegistration.Prepare)
	// before the note is stored.
	PluginOptions map[string]json.RawMessage `json:"pluginOptions"`
}

// PollRequest is the poll part of a create note request.
//
// expiresAt と expiredAfter は宣言で integer なので、本家の ajv と同じく 10.0 も
// 受ける (#3884。下書きの handler_drafts.go と同じ)。
type PollRequest struct {
	Choices      []string   `json:"choices"`
	Multiple     bool       `json:"multiple"`
	ExpiresAt    *jsnum.Int `json:"expiresAt"`
	ExpiredAfter *jsnum.Int `json:"expiredAfter"`
}

// Create handles POST /api/notes/create.
func (h *Handler) Create(c *echo.Context) error {
	user := middleware.GetUser(c)

	var req CreateRequest
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}

	// fileIds ?? mediaIds (upstream alias、#1538)。fileIds が空のときのみ
	// mediaIds をフォールバックで使う。
	fileIDs := req.FileIDs
	if len(fileIDs) == 0 && len(req.MediaIDs) > 0 {
		fileIDs = req.MediaIDs
	}

	// 入力検証 (upstream notes/create.ts paramDef、#1538)。違反は 400 INVALID_PARAM。
	if err := validateCreateInput(&req, fileIDs); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", err.Error(), apierr.UUIDInvalidParam))
	}

	in := note.CreateInput{
		User:               user,
		Text:               req.Text,
		CW:                 req.CW,
		Visibility:         model.NoteVisibility(req.Visibility),
		VisibleUserIDs:     req.VisibleUserIDs,
		LocalOnly:          req.LocalOnly,
		ReactionAcceptance: req.ReactionAcceptance,
		FileIDs:            fileIDs,
		ReplyID:            req.ReplyID,
		RenoteID:           req.RenoteID,
		ChannelID:          req.ChannelID,
		NoExtractMentions:  req.NoExtractMentions,
		NoExtractHashtags:  req.NoExtractHashtags,
		NoExtractEmojis:    req.NoExtractEmojis,
	}
	// preparedID はプラグインに条件を書かせたノートの ID。書かせた後にノートを
	// 保存しなかったら、プラグインに片付けさせる (#4202)。
	var preparedID string
	if len(req.PluginOptions) > 0 {
		options := req.PluginOptions
		reqCtx := c.Request().Context()
		in.BeforeInsert = func(noteID string) error {
			preparedID = noteID
			return h.noteDelivery.Prepare(reqCtx, noteID, user.ID, options)
		}
	}

	if req.Poll != nil {
		in.Poll = &note.PollInput{
			Choices:  req.Poll.Choices,
			Multiple: req.Poll.Multiple,
		}
		// Misskey TS API 互換: expiresAt (絶対 unix ms) と expiredAfter (相対 ms)
		// のどちらか / 両方が送られる。frontend の form は「期限なし / 日時指定 /
		// X 後」の 3 択で、相対指定時は expiredAfter のみが入る。
		// #2106 L6: 両方来た時は upstream create.ts:230 と同じく expiredAfter (相対) を優先する
		// (旧コメントの『TS PollService』は誤り、endpoint の create.ts が expiry を決定する)。
		//
		// 期限が上限 (9999-12-30T23:59:59.999Z) を超える値は 400 INVALID_PARAM で
		// 弾く。upstream は JS の Date の上限 (+275760 年) まで受け付け、それを
		// 超えると Invalid Date で保存に失敗する (500)。上限の理由は
		// note.MaxPollExpiresAtUnixMilli にある (#3443)。
		var (
			t      time.Time
			hasExp bool
			expErr error
		)
		switch {
		case req.Poll.ExpiredAfter != nil:
			t, expErr = note.PollExpiresAtAfter(time.Now(), int64(*req.Poll.ExpiredAfter))
			hasExp = true
		// 本家は `ps.poll.expiresAt ? new Date(...) : null` なので、0 (と -0) は偽として
		// 期限なしになる。0 を時刻として読むと過去なので、期限切れで断っていた (#3884)。
		case req.Poll.ExpiresAt != nil && *req.Poll.ExpiresAt != 0:
			t, expErr = note.PollExpiresAtFromUnixMilli(int64(*req.Poll.ExpiresAt))
			hasExp = true
		}
		if expErr != nil {
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", expErr.Error(), apierr.UUIDInvalidParam))
		}
		if hasExp {
			in.Poll.ExpiresAt = &t
		}
	}

	created, err := h.createService.Create(in)
	if preparedID != "" {
		h.forgetUnfederatedNote(preparedID, err)
	}
	if err != nil {
		switch {
		case errors.Is(err, note.ErrNoteContentRequired):
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "Text, fileIds, or renoteId is required.", apierr.UUIDInvalidParam))
		case errors.Is(err, note.ErrFederationDisabled):
			return c.JSON(http.StatusBadRequest, apierr.Error("FEDERATION_DISABLED", "This account cannot perform remote actions.", "abdc2832-1f6d-4a33-8a10-b5731ca33884"))
		case errors.Is(err, note.ErrReplyTargetNotFound):
			return apierr.JSONNoSuchReplyTarget(c)
		case errors.Is(err, note.ErrRenoteTargetNotFound):
			return apierr.JSONNoSuchRenoteTarget(c)
		case errors.Is(err, note.ErrCannotReplyToInvisibleNote):
			return apierr.JSONCannotReplyToAnInvisibleNote(c)
		case errors.Is(err, note.ErrCannotRenoteInvisibleNote):
			return apierr.JSONCannotRenoteDueToVisibility(c)
		case errors.Is(err, note.ErrChannelNotFound):
			return apierr.JSONNoSuchChannel(c)
		case errors.Is(err, note.ErrCannotRenoteToAPureRenote):
			return apierr.JSONCannotRenoteToAPureRenote(c)
		case errors.Is(err, note.ErrCannotReplyToAPureRenote):
			return apierr.JSONCannotReplyToAPureRenote(c)
		case errors.Is(err, note.ErrCannotReplyToSpecifiedVisibility):
			return apierr.JSONCannotReplyToSpecifiedVisibilityNoteWithExtendedVisibility(c)
		case errors.Is(err, note.ErrYouHaveBeenBlocked):
			return apierr.JSONYouHaveBeenBlocked(c)
		case errors.Is(err, note.ErrCannotCreateAlreadyExpiredPoll):
			return apierr.JSONCannotCreateAlreadyExpiredPoll(c)
		case errors.Is(err, note.ErrNoSuchFile):
			return apierr.JSONNoSuchFile(c)
		case errors.Is(err, note.ErrCannotRenoteOutsideOfChannel):
			return apierr.JSONCannotRenoteOutsideOfChannel(c)
		case errors.Is(err, note.ErrContainsProhibitedWords):
			return apierr.JSONContainsProhibitedWords(c)
		case errors.Is(err, note.ErrContainsTooManyMentions):
			return apierr.JSONContainsTooManyMentions(c)
		case errors.Is(err, notedelivery.ErrUnknownPlugin), errors.Is(err, notedelivery.ErrBadOption):
			// プラグインの返したメッセージは利用者に見せない (内部の事情を含みうる)。
			return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "pluginOptions is invalid.", apierr.UUIDInvalidParam))
		}
		return apierr.JSONInternalError(c)
	}

	packed := h.entityPacker.PackNoteWithInstance(c.Request().Context(), created, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	s := []entity.NoteEntity{packed}
	h.fieldResolver().Apply(s, user)
	h.noteHider.HideEmbeds(user, s)
	return c.JSON(http.StatusOK, map[string]any{
		"createdNote": s[0],
	})
}

// maxNoteTextLength mirrors upstream MAX_NOTE_TEXT_LENGTH (const.ts、#1538)。
const maxNoteTextLength = 3000

// validateCreateInput enforces the upstream notes/create.ts paramDef limits
// (text/cw length, poll choices, fileIds count) and the text-only [^\s]+ rule.
// fileIDs is the effective attachment list after the fileIds/mediaIds merge.
// Returns a non-nil error (its message becomes the INVALID_PARAM body) on the
// first violation, matching upstream's 400 rejection (#1538)。
func validateCreateInput(req *CreateRequest, fileIDs []string) error {
	// **NUL と不正な UTF-8 も落とす。** note.text / cw は text 列で、そのまま INSERT
	// すると PostgreSQL が SQLSTATE 22021 で落ち、認証済みの利用者が 1 文字で 500 を
	// 起こせた (#3025 と同じ型)。既存の 400 に畳む。
	if req.Text != nil && !colfit.Fits(*req.Text, maxNoteTextLength) {
		return errors.New("text is too long or contains characters that cannot be stored")
	}
	if req.CW != nil {
		if n := len([]rune(*req.CW)); n < 1 || n > 100 || !colfit.Storable(*req.CW) {
			return errors.New("cw must be between 1 and 100 characters")
		}
	}
	if len(fileIDs) > 16 {
		return errors.New("too many files (max 16)")
	}
	if req.Poll != nil {
		if n := len(req.Poll.Choices); n < 2 || n > 10 {
			return errors.New("poll must have between 2 and 10 choices")
		}
		seen := make(map[string]bool, len(req.Poll.Choices))
		for _, ch := range req.Poll.Choices {
			if n := len([]rune(ch)); n < 1 || n > 50 || !colfit.Storable(ch) {
				return errors.New("each poll choice must be between 1 and 50 characters")
			}
			// upstream notes/create.ts poll.choices は uniqueItems:true (#2027)。
			if seen[ch] {
				return errors.New("poll choices must be unique")
			}
			seen[ch] = true
		}
		// upstream poll.expiredAfter は minimum:1 (#2027)。
		if req.Poll.ExpiredAfter != nil && *req.Poll.ExpiredAfter < 1 {
			return errors.New("expiredAfter must be at least 1")
		}
	}
	// text のみで成立する note (renote/file/poll 無し) は空白だけの text を弾く
	// (upstream の pattern '[^\\s]+')。text=nil の content-less は service 側の
	// ErrNoteContentRequired に委ねる。空白は JavaScript の \s で数える。Go の
	// strings.TrimSpace は U+0085 を削り U+FEFF を削らないので、本家と判定が分かれた
	// (#3884)。
	if req.RenoteID == nil && len(fileIDs) == 0 && req.Poll == nil && req.Text != nil {
		if !jsstr.HasNonSpace(*req.Text) {
			return errors.New("text must contain at least one non-whitespace character")
		}
	}
	// visibility / reactionAcceptance enum (#1930)。notes/drafts/create と共有する
	// (#1934)。
	return validateNoteEnums(req.Visibility, req.ReactionAcceptance)
}

// validateNoteEnums checks the visibility / reactionAcceptance enum values shared
// by notes/create and notes/drafts/create (upstream create.ts:132,138 /
// drafts/create.ts:161,168). An empty visibility (the service defaults it to
// public) and a nil reactionAcceptance (no restriction) are allowed; any other
// value outside the enum returns an error that maps to INVALID_PARAM (#1930 / #1934).
func validateNoteEnums(visibility string, reactionAcceptance *string) error {
	switch model.NoteVisibility(visibility) {
	case "", model.NoteVisibilityPublic, model.NoteVisibilityHome, model.NoteVisibilityFollowers, model.NoteVisibilitySpecified:
	default:
		return errors.New("visibility must be one of public, home, followers, specified")
	}
	if reactionAcceptance != nil {
		switch *reactionAcceptance {
		case "likeOnly", "likeOnlyForRemote", "nonSensitiveOnly", "nonSensitiveOnlyForLocalLikeOnlyForRemote":
		default:
			return errors.New("invalid reactionAcceptance")
		}
	}
	return nil
}

// ShowRequest is the request body for notes/show.
type ShowRequest struct {
	NoteID string `json:"noteId"`
}

// Show handles POST /api/notes/show.
func (h *Handler) Show(c *echo.Context) error {
	var req ShowRequest
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	packed, refusal := h.show(c.Request().Context(), middleware.GetUser(c), req.NoteID)
	switch refusal {
	case showLookupFailed:
		return apierr.JSONInternalError(c)
	case showNoSuchNote:
		return apierr.JSONNoSuchNote(c)
	case showRestrictedByUser:
		return c.JSON(http.StatusBadRequest, apierr.Error("CONTENT_RESTRICTED_BY_USER", "This content is not available because the author requires sign-in to view it.", "fbcc002d-37d9-4944-a6b0-d9e29f2d33ab"))
	case showRestrictedByServer:
		return c.JSON(http.StatusBadRequest, apierr.Error("CONTENT_RESTRICTED_BY_SERVER", "This content is not available for visitors on this server.", "145f88d2-b03d-4087-8143-a78928883c4b"))
	}
	return c.JSON(http.StatusOK, packed)
}

// showRefusal is the reason notes/show declines to return a note.
type showRefusal int

const (
	showOK showRefusal = iota
	showNoSuchNote
	showRestrictedByUser
	showRestrictedByServer
	// showLookupFailed means the note could not be read, not that it is missing.
	showLookupFailed
)

// ShowForVisitor returns what notes/show returns to a signed-out visitor, and
// false whenever notes/show would answer with an error instead.
//
// ノートのページの HTML に埋める中身 (misskey_clientCtx、#4271) はこれだけを通す。
// HTML の側で別に組み立てると、未ログインに伏せる規則 (公開範囲、作者の設定、
// ピン留め、プラグインの条件) に後から入る修正が HTML だけ取り残され、本文が
// HTML から読めてしまう。
func (h *Handler) ShowForVisitor(ctx context.Context, noteID string) (entity.NoteEntity, bool) {
	if noteID == "" {
		return entity.NoteEntity{}, false
	}
	packed, refusal := h.show(ctx, nil, noteID)
	return packed, refusal == showOK
}

// show is notes/show without the HTTP layer. Show and ShowForVisitor share it
// so that the page HTML embeds exactly the API response.
func (h *Handler) show(ctx context.Context, viewer *model.User, noteID string) (entity.NoteEntity, showRefusal) {
	n, err := h.lookupForShow(noteID)
	if err != nil {
		if !errors.Is(err, note.ErrNoteNotFound) {
			// **DBの障害をnot-foundに丸めない** (#4577)。
			slog.ErrorContext(ctx, "notes/show: cannot look up the note", "noteId", noteID, "err", err)
			return entity.NoteEntity{}, showLookupFailed
		}
		return entity.NoteEntity{}, showNoSuchNote
	}
	// 退会したローカルの利用者のノートは、モデレーター以外には無いものとして
	// 扱う (#3207 で行もノートも残る)。凍結した利用者のノートは本家と同じく
	// ID を知っていれば返すので、凍結の判定ではなく退会の判定で見る。
	viewerIsMod := h.viewerIsModerator(viewer)
	if !viewerIsMod && notesfilter.IsDeletedLocalAuthor(n.User) {
		return entity.NoteEntity{}, showNoSuchNote
	}

	// 未ログイン閲覧の制限 (upstream notes/show.ts:69-79, #1538)。
	//   1. 著者が requireSigninToViewContents=true → CONTENT_RESTRICTED_BY_USER
	//   2. server の ugcVisibilityForVisitor='none' → CONTENT_RESTRICTED_BY_SERVER
	//   3. 'local' かつ remote note → CONTENT_RESTRICTED_BY_SERVER
	// ログイン済み viewer には一切適用しない。
	if viewer == nil {
		if n.User != nil && n.User.RequireSigninToViewContents {
			return entity.NoteEntity{}, showRestrictedByUser
		}
		if v := h.ugcVisibilityNow(); v == "none" || (v == "local" && n.UserHost != nil) {
			return entity.NoteEntity{}, showRestrictedByServer
		}
	}

	packed := h.entityPacker.PackNoteWithInstance(ctx, n, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	s := []entity.NoteEntity{packed}
	h.fieldResolver().Apply(s, viewer)
	if h.isCurrentlyPinned(n) {
		h.noteHider.HidePinnedNotes(viewer, s)
	} else {
		h.noteHider.HideEmbeds(viewer, s)
	}
	// #2106 H1: ID-known doctrine (#799) で note は 200 で返すが、follower/specified を
	// 見られない viewer (非フォロワー/匿名/非対象) には upstream NoteEntityService.hideNote
	// 同様に本文 (text/cw/files/poll/visibleUserIds) を blank する。これを欠くと ID を
	// 知るだけで非公開ノートの本文が full leak する。upstream は shouldHideNote=true の
	// とき 200 + blanked content を返す挙動と一致 (status は #799 で 200 を維持)。
	if h.queryService != nil && !h.queryService.CanSee(viewer, n) {
		entity.HideNoteEntity(&s[0])
	}
	// プラグインの条件で自分のホストに見せないノートは、ログインしていない閲覧者には
	// 本文を伏せる (#4203)。見られない公開範囲のノートと同じ形 (200 + isHidden) に
	// するので、本家のクライアントはそのまま表示できる。
	if viewer == nil && n.UserHost == nil && h.noteDelivery.HiddenFromVisitors(ctx, []string{n.ID})[n.ID] {
		entity.HideNoteEntity(&s[0])
	}
	if !viewerIsMod {
		notehide.HideDeletedLocalEmbeds(n, &s[0])
	}
	return s[0], showOK
}

// viewerIsModerator reports whether viewer may read notes of local users who
// deleted their account. Anonymous viewers and an unwired checker are not.
func (h *Handler) viewerIsModerator(viewer *model.User) bool {
	return viewer != nil && h.moderatorChecker != nil && h.moderatorChecker.IsModerator(viewer.ID)
}

func (h *Handler) isCurrentlyPinned(n *model.Note) bool {
	if h.piningRepo == nil || n == nil {
		return false
	}
	p, err := h.piningRepo.FindByPair(n.UserID, n.ID)
	return err == nil && p != nil
}

// lookupForShow fetches the note for the /api/notes/show endpoint.
//
// upstream Misskey TS は ID 指定の notes/show では visibility 違反でも
// note を返す (= ID を既に知っている viewer には公開する設計、#799)。
// drop-in 互換のため mk-go も follow-only / specified note を 200 で
// 返す。timeline / replies / renotes 等の二次経路では引き続き
// requireVisible (CanSeeNote) で filter するので、visibility leak は
// "直接 ID を知っている人にだけ" に留まる。
//
// QueryService が wire されていない場合は ErrNoteNotFound を返して安全
// 側に倒す (= production では router.go で常に wire される)。
func (h *Handler) lookupForShow(noteID string) (*model.Note, error) {
	if h.queryService == nil {
		return nil, note.ErrNoteNotFound
	}
	return h.queryService.ShowForAPIOnPrimary(noteID)
}

// DeleteRequest is the request body for notes/delete.
type DeleteRequest struct {
	NoteID string `json:"noteId"`
}

// Delete handles POST /api/notes/delete.
func (h *Handler) Delete(c *echo.Context) error {
	user := middleware.GetUser(c)

	var req DeleteRequest
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}

	// moderator / admin は他人の note も削除できる (本家 NoteDeleteService の
	// isModerator bypass、#1538)。checker 未配線時は false (= 著者のみ)。
	isMod := h.moderatorChecker != nil && h.moderatorChecker.IsModerator(user.ID)
	if err := h.deleteService.DeleteAs(user, isMod, req.NoteID); err != nil {
		switch {
		case errors.Is(err, note.ErrNoteNotFound):
			// notes/delete は汎用 UUIDNoSuchNote ではなく endpoint 固有 id を使う
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "490be23f-8c1f-4796-819f-94cb4f9d1630"))
		case errors.Is(err, note.ErrNoteAccessDenied):
			return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "You are not the author of this note.", "fe8d7103-0ea8-4ec3-814d-f8b401dc69e9"))
		default:
			return apierr.JSONInternalError(c)
		}
	}

	return c.NoContent(http.StatusNoContent)
}

// listRequest is the common pagination request shared by renotes/replies/children.
type listRequest struct {
	NoteID    string     `json:"noteId"`
	Limit     *jsnum.Int `json:"limit"`
	SinceID   string     `json:"sinceId"`
	UntilID   string     `json:"untilId"`
	SinceDate *jsnum.Int `json:"sinceDate"`
	UntilDate *jsnum.Int `json:"untilDate"`
}

// resolve validates limit and resolves the date cursors. ok=false は
// limit が upstream paramDef の範囲外で、呼び出し側は 400 を返す。
func (r *listRequest) resolve(gen id.Generator) bool {
	limit, ok := pagination.ResolveLimit(r.Limit.IntPtr(), 10, 100)
	if !ok {
		return false
	}
	v := jsnum.Int(limit)
	r.Limit = &v
	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。serveList から
	// 呼ばれて Renotes / Replies / Children の 3 handler で一括適用される。
	// **列に入らないカーソルもここで ok=false にする (#3025)。**
	cursorSince, cursorUntil, cursorOK := id.NormalizeCursorIDFirst(gen, r.SinceID, r.UntilID, r.SinceDate.Int64Ptr(), r.UntilDate.Int64Ptr())
	if !cursorOK {
		return false
	}
	r.SinceID, r.UntilID = cursorSince, cursorUntil
	return true
}

// Renotes handles POST /api/notes/renotes.
func (h *Handler) Renotes(c *echo.Context) error {
	return h.serveList(c, "12908022-2e21-46cd-ba6a-3edaf6093f46", func(viewer *model.User, req listRequest) ([]*model.Note, error) {
		return h.queryService.ListRenotes(viewer, req.NoteID, req.UntilID, req.SinceID, int(*req.Limit))
	})
}

// Replies handles POST /api/notes/replies.
func (h *Handler) Replies(c *echo.Context) error {
	return h.serveList(c, apierr.UUIDNoSuchNote, func(viewer *model.User, req listRequest) ([]*model.Note, error) {
		return h.queryService.ListReplies(viewer, req.NoteID, req.UntilID, req.SinceID, int(*req.Limit))
	})
}

// Children handles POST /api/notes/children.
func (h *Handler) Children(c *echo.Context) error {
	return h.serveList(c, apierr.UUIDNoSuchNote, func(viewer *model.User, req listRequest) ([]*model.Note, error) {
		return h.queryService.ListChildren(viewer, req.NoteID, req.UntilID, req.SinceID, int(*req.Limit))
	})
}

func (h *Handler) serveList(c *echo.Context, noSuchNoteID string, fn func(*model.User, listRequest) ([]*model.Note, error)) error {
	var req listRequest
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	if !req.resolve(h.idGen) {
		return apierr.JSONInvalidParam(c)
	}

	viewer := middleware.GetUser(c)
	notes, err := fn(viewer, req)
	if err != nil {
		if errors.Is(err, note.ErrNoteNotFound) {
			// upstream は notes/renotes 等で NO_SUCH_NOTE に endpoint 固有 id を割り当てる
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", noSuchNoteID))
		}
		return apierr.JSONInternalError(c)
	}
	// upstream children/replies/renotes の generateVisibilityQuery は、未ログインの
	// 閲覧者に ugcVisibilityForVisitor=none で `1=0` を足す。対象ノートの存在確認
	// (NO_SUCH_NOTE) は従来どおり先に済ませる (upstream renotes も getNote が先)。
	// `local` は upstream もここでは絞らない。
	if h.visitorHidesAll(viewer) {
		return c.JSON(http.StatusOK, []any{})
	}
	// upstream children/replies/renotes は generateBaseNoteFilteringQuery で
	// 被block / mute / instance-mute を除外する (#1554)。QueryService は
	// 可視性しか見ないため、antennas/roles と同じ post-fetch filter をここで
	// 適用する (blocked-host / suspended は別 follow-up)。
	notes, err = h.applyMuteBlock(viewer, notes)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, h.packManyWithoutHardMute(c.Request().Context(), notes, viewer))
}

// applyMuteBlock filters out notes the viewer should not see per the mute/block
// dimensions of upstream generateBaseNoteFilteringQuery: muted-user / 被block /
// muted-instance (note/reply/renote の author いずれか一致で除外)。
// **channel-mute も適用する。upstream より厳しい側への意図的な乖離。**
// upstream の generateBaseNoteFilteringQuery (QueryService.ts:93-112) は
// blocked-host / suspended / muted-user / blocked-user だけで、channel-mute は
// timeline 系にしか無い。mk-go はミュートしたチャンネルの投稿が
// children/replies/renotes から出てくるほうを問題とみなして渡している。
// **以前この GoDoc は「nil を渡して適用しない」と書いていたが実装と逆だった。**
// blocked-host / suspended は別 follow-up。blockingRepo 未配線 / viewer nil なら
// no-op。fail-closed: lookup / filter エラーは呼び出し側で 500 にする。
func (h *Handler) applyMuteBlock(viewer *model.User, notes []*model.Note) ([]*model.Note, error) {
	return h.newMuteBlockFilter(viewer)(notes)
}

// newMuteBlockFilter returns applyMuteBlock for one viewer with its lookups
// (mute / block sets and meta.blockedHosts) loaded at most once, on first use.
// Notes that already passed an earlier call are not checked again. The
// returned func is not safe for concurrent use.
//
// timeline は Redis を読み進める回ごとにこれを呼び (TimelineFilter.PageFilter、
// #3448)、service から戻った後にもう一度通す。どちらも 1 リクエストの中で
// 使い回すので、mute / block / meta の読み込みは 1 回で済む。
//
// **通過済みの note は判定し直さない。** 2 回目の呼び出しで実際に落とす対象は
// DB fallback の行だけで、Redis の行は 1 回目で通過している。全件に掛け直すと、
// リノート先の入れ子検査 (FindManyByIDsWithUser) がリクエストごとに 1 本余計に
// 走る。判定は ID で覚える (DB と Redis で同じ note でも別のポインタになりうる)。
// 同じ ID を判定し直さなくてよいのは、DB fallback の範囲が fallbackRange で
// Redis から解決した範囲と重ならず、同じ ID が別の内容で来ないため。
// fallbackRange を変えるときはこの前提も見直すこと。
func (h *Handler) newMuteBlockFilter(viewer *model.User) func([]*model.Note) ([]*model.Note, error) {
	return h.newMuteBlockFilterWith(viewer, h.newRequestRelations(viewer))
}

// newMuteBlockFilterWith is newMuteBlockFilter reading the mute / block /
// channel-mute lists from rel, so a timeline shares them with its
// TimelineFilter instead of loading them a second time (#3607).
func (h *Handler) newMuteBlockFilterWith(viewer *model.User, rel *requestRelations) func([]*model.Note) ([]*model.Note, error) {
	var (
		loaded  bool
		sets    notesfilter.MuteBlockSets
		blocked []string
		passed  = make(map[string]struct{})
	)
	return func(notes []*model.Note) ([]*model.Note, error) {
		if !loaded {
			// muted-user / blocked-user / muted-channel / muted-instances は viewer 視点
			// なので anonymous では対象外。
			if viewer != nil && h.blockingRepo != nil {
				// channelMutingRepo を渡さないと MutedChannelIDs が空のままになり、
				// チャンネルミュートが post-fetch 側で一切効かない。
				muting, blocking, channelMuting := rel.listers()
				s, err := notesfilter.LoadMuteBlockSets(viewer, muting, blocking, channelMuting, h.userRepo)
				if err != nil {
					return nil, err
				}
				sets = s
			}
			b, err := h.blockedHosts()
			if err != nil {
				return nil, err
			}
			blocked = b
			loaded = true
		}
		fresh := make([]*model.Note, 0, len(notes))
		for _, n := range notes {
			if n == nil {
				continue
			}
			if _, ok := passed[n.ID]; !ok {
				fresh = append(fresh, n)
			}
		}
		// sets が空 (anonymous / 未配線) か fresh が空なら、ApplyMuteBlockChannel は
		// 何も引かずに返す。
		kept, err := notesfilter.ApplyMuteBlockChannel(fresh, sets, h.noteRepo)
		if err != nil {
			return nil, err
		}
		// suspended-user / blocked-host は upstream generateBaseNoteFilteringQuery と
		// 同じく viewer 不問で常に除外する (#1783。children/replies/renotes/mentions/
		// search-by-tag/featured の post-fetch 経路で漏れていた)。blockedHosts が
		// 空 (metaRepo 未配線) なら ApplyBlockedHosts は no-op。
		// ApplySuspended は退会したローカルの利用者のノートも落とす (#4385)。
		// 凍結と同じく、一覧ではモデレーターにも出さない。
		kept = notesfilter.ApplyBlockedHosts(notesfilter.ApplySuspended(kept), blocked)
		for _, n := range kept {
			passed[n.ID] = struct{}{}
		}
		return keepPassed(notes, passed), nil
	}
}

// keepPassed returns the notes whose id is in passed, in input order. 空でも
// 非 nil を返す (TimelineFilter.PageFilter の契約)。
func keepPassed(notes []*model.Note, passed map[string]struct{}) []*model.Note {
	out := make([]*model.Note, 0, len(notes))
	for _, n := range notes {
		if n == nil {
			continue
		}
		if _, ok := passed[n.ID]; ok {
			out = append(out, n)
		}
	}
	return out
}

// blockedHosts returns meta.blockedHosts, or nil when the meta repo is unwired.
func (h *Handler) blockedHosts() ([]string, error) {
	if h.metaRepo == nil {
		return nil, nil
	}
	meta, err := h.metaRepo.Fetch()
	if err != nil {
		return nil, err
	}
	return meta.BlockedHosts, nil
}

// applyThreadMute drops notes belonging to a thread the viewer has muted
// (upstream generateMutedNoteThreadQuery、#1554)。threadMutingRepo 未配線 /
// viewer nil なら no-op。fail-closed: lookup エラーは呼び出し側で 500 にする。
func (h *Handler) applyThreadMute(viewer *model.User, notes []*model.Note) ([]*model.Note, error) {
	if viewer == nil || h.threadMutingRepo == nil {
		return notes, nil
	}
	ids, err := h.threadMutingRepo.ListMutedThreadIDs(viewer.ID)
	if err != nil {
		return nil, err
	}
	return notesfilter.ApplyThreadMute(notes, ids), nil
}

// SearchRequest is the request body for notes/search.
//
// Misskey 本家と互換のフィールド構成。`sinceDate` / `untilDate` (unix milli)
// が指定されたときは ID generator で対応する note ID に変換し、`sinceId` /
// `untilId` のフォールバックとして使う。`host == "."` はローカル限定検索。
type SearchRequest struct {
	Query     string     `json:"query"`
	Limit     *jsnum.Int `json:"limit"`
	Offset    jsnum.Int  `json:"offset"`
	SinceID   string     `json:"sinceId"`
	UntilID   string     `json:"untilId"`
	SinceDate *jsnum.Int `json:"sinceDate"`
	UntilDate *jsnum.Int `json:"untilDate"`
	UserID    string     `json:"userId"`
	ChannelID string     `json:"channelId"`
	Host      string     `json:"host"`
	// rangeStartAt / rangeEndAt は投稿日時範囲 (epoch ms、upstream #16119 #2069)。
	// sinceDate/untilDate (cursor 正規化用) とは別物で、cursor と独立に AND される。
	RangeStartAt *jsnum.Int `json:"rangeStartAt"`
	RangeEndAt   *jsnum.Int `json:"rangeEndAt"`
}

// Search handles POST /api/notes/search.
func (h *Handler) Search(c *echo.Context) error {
	var req SearchRequest
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	if h.searchService == nil {
		return apierr.JSONInternalError(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}

	// sinceDate / untilDate を ID のカーソルに正規化 (#1166)。
	sinceID, untilID, cursorOK := id.NormalizeCursor(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}

	viewer := middleware.GetUser(c)

	// upstream search.ts は requireCredential:false で匿名も handler に到達させ、
	// canSearchNotes role policy が false なら UNAVAILABLE を返す (#1783)。匿名は
	// base policy で評価する (GetUserPolicies("") = base)。以前は route 側で
	// RequireAuth(401) + RequireRolePolicy(403 ROLE_PERMISSION_DENIED) を課して
	// いた。policyProvider 未配線時 (test) は gate を skip。
	if h.policyProvider != nil {
		uid := ""
		if viewer != nil {
			uid = viewer.ID
		}
		if v, ok := h.policyProvider.GetUserPolicies(uid)["canSearchNotes"].(bool); !ok || !v {
			return c.JSON(http.StatusBadRequest, apierr.Error("UNAVAILABLE", "Search of notes unavailable.", "0b44998d-77aa-4427-80d0-d2c9b8523011"))
		}
	}

	// 未ログインの閲覧者には ugcVisibilityForVisitor を掛ける (upstream
	// SearchService: SQL 経路は generateVisibilityQuery / generateUgcVisibilityQueryForVisitor、
	// Meilisearch 経路は `none` で [] と `local` で userHost IS NULL)。`none` は
	// provider を呼ばずに返す。空クエリは従来どおり provider 側の INVALID_PARAM に任せる。
	localUsersOnly := false
	if viewer == nil && req.Query != "" {
		policy := h.ugcVisibilityNow()
		if ugcvisibility.HidesAll(policy) {
			return c.JSON(http.StatusOK, []any{})
		}
		localUsersOnly = policy == ugcvisibility.Local
	}

	opts := search.SearchOpts{
		UserID:         req.UserID,
		ChannelID:      req.ChannelID,
		Host:           req.Host,
		RangeStartAt:   req.RangeStartAt.Int64Ptr(),
		RangeEndAt:     req.RangeEndAt.Int64Ptr(),
		LocalUsersOnly: localUsersOnly,
	}
	// upstream searchNoteByLike / searchNoteByMeilisearch は generateBaseNoteFilteringQuery
	// で suspended-user / blocked-host (匿名でも) と被block/mute/renote-mute user の note を
	// 除外する。provider は visibility しか掛けないため、search-by-tag 等と同じく post-fetch で
	// applyMuteBlock を適用する (#1938、searchVisiblePage の中)。upstream search は
	// thread-mute を掛けないため applyThreadMute は不要。
	packed, err := h.searchVisiblePage(c.Request().Context(), viewer, limit,
		searchPage{sinceID: sinceID, untilID: untilID, offset: int(req.Offset)},
		func(p searchPage) ([]*model.Note, error) {
			o := opts
			o.Offset = p.offset
			return h.searchService.SearchNote(viewer, req.Query, o, search.Pagination{
				UntilID: p.untilID,
				SinceID: p.sinceID,
				Limit:   limit,
			})
		})
	if err != nil {
		// 空クエリは invalidParam として返す。
		// それ以外のエラー (DB障害など) はinternalErrorで返す。
		if errors.Is(err, search.ErrEmptyQuery) {
			return apierr.JSONInvalidParam(c)
		}
		// fulltextSearch.provider="none" 時は ErrUnavailable を 400
		// UNAVAILABLE に翻訳する (= upstream Misskey TS と同 shape、#877)。
		if errors.Is(err, search.ErrUnavailable) {
			return c.JSON(http.StatusBadRequest, apierr.Error("UNAVAILABLE", "Search of notes unavailable.", "0b44998d-77aa-4427-80d0-d2c9b8523011"))
		}
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, packed)
}

// maxSearchRefills caps the extra fetches searchVisiblePage makes to refill a
// page whose notes were hidden from the viewer. listPublicNotes uses the same cap.
const maxSearchRefills = 3

// searchPage is the cursor of one fetch made by searchVisiblePage.
type searchPage struct {
	sinceID string
	untilID string
	offset  int
}

// searchVisiblePage runs a note search for notes/search and
// notes/search-by-tag and returns up to limit notes whose own content the
// viewer can read.
//
// fetch must return the notes of one page in the backend's order, before the
// mute / block filter. When the notes left after the filters are fewer than
// limit and the fetch returned a full page, it fetches the following page (at
// most maxSearchRefills times). It never returns hidden notes, even when that
// leaves the page empty.
//
// 本文を見せないノートは、検索の結果にも載せない。本文の検索は本文を読める
// ノートだけを対象にするため。除くのは LIMIT の後なので、除いて空いた分は続きを
// 取って埋める。空のページを返すと、本家の frontend (paginator.ts) は続きを
// 読むのをやめ、それより古いノートに辿り着けなくなるため。
// 続きは、最後に取得したノートを cursor にして取る。向きは取得したページの並び
// から決める (SQL の backend は sinceId だけのとき昇順、Meilisearch は常に降順)。
// offset で読んでいる要求は、cursor ではなく offset を進めて続きを取る。
// 上限まで取っても 1 件も残らないときも、隠れるノートは返さない (空で返す)。
// isHidden の形で返すと、そのノートが検索語に一致したことが分かるため。
// 埋め込み (renote / reply) だけが隠れたノートは、本文が見えているので残す。
func (h *Handler) searchVisiblePage(ctx context.Context, viewer *model.User, limit int, first searchPage, fetch func(searchPage) ([]*model.Note, error)) ([]entity.NoteEntity, error) {
	muteBlock := h.newMuteBlockFilter(viewer)
	out := []entity.NoteEntity{}
	page := first
	for attempt := 0; attempt <= maxSearchRefills; attempt++ {
		raw, err := fetch(page)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			break
		}
		filtered, err := muteBlock(raw)
		if err != nil {
			return nil, err
		}
		packed := h.packMany(ctx, filtered, viewer)
		for _, n := range packed {
			if n.IsHidden {
				continue
			}
			out = append(out, n)
			if len(out) == limit {
				return out, nil
			}
		}
		if len(raw) < limit {
			// 結果の終わりまで読んだ。隠れるノートしか無くても空で返してよい。
			return out, nil
		}
		page = nextSearchPage(page, raw)
	}
	return out, nil
}

// nextSearchPage returns the cursor of the page that follows raw.
func nextSearchPage(page searchPage, raw []*model.Note) searchPage {
	if page.offset > 0 {
		page.offset += len(raw)
		return page
	}
	last := raw[len(raw)-1].ID
	ascending := page.sinceID != "" && page.untilID == ""
	if len(raw) >= 2 {
		ascending = raw[0].ID < last
	}
	if ascending {
		page.sinceID = last
	} else {
		page.untilID = last
	}
	return page
}

// State handles POST /api/notes/state.
func (h *Handler) State(c *echo.Context) error {
	var req ShowRequest
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	viewer := middleware.GetUser(c)
	st, err := h.queryService.State(viewer, req.NoteID)
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。`State` は #2799 で
		// raw DB error も返すようになったので、sentinel かどうかで分ける。
		if !errors.Is(err, note.ErrNoteNotFound) {
			return apierr.JSONInternalError(c)
		}
		return apierr.JSONNoSuchNote(c)
	}
	return c.JSON(http.StatusOK, st)
}

// ConversationRequest is the request body for notes/conversation.
type ConversationRequest struct {
	NoteID string     `json:"noteId"`
	Limit  *jsnum.Int `json:"limit"`
	Offset jsnum.Int  `json:"offset"`
}

// Conversation handles POST /api/notes/conversation.
func (h *Handler) Conversation(c *echo.Context) error {
	var req ConversationRequest
	if err := c.Bind(&req); err != nil || req.NoteID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	if req.Offset < 0 {
		req.Offset = 0
	}

	viewer := middleware.GetUser(c)
	// upstream conversation.ts は ugcVisibilityForVisitor=none の未ログインの
	// 閲覧者に、ノートを引く前に [] を返す。`local` は upstream も絞らない。
	if h.visitorHidesAll(viewer) {
		return c.JSON(http.StatusOK, []any{})
	}
	viewerIsMod := h.viewerIsModerator(viewer)
	// 起点が退会したローカルの利用者のノートなら、無いノートと同じに扱う (#4385)。
	// 200 で返すと、ノートが残っていることが分かる。
	if !viewerIsMod {
		start, ferr := h.noteRepo.FindByIDWithUser(req.NoteID)
		if ferr != nil && !repository.IsNotFound(ferr) {
			return apierr.JSONInternalError(c)
		}
		if start != nil && notesfilter.IsDeletedLocalAuthor(start.User) {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "e1035875-9551-45ec-afa8-1ded1fcb53c8"))
		}
	}
	notes, err := h.queryService.Conversation(viewer, req.NoteID, limit, int(req.Offset))
	if err != nil {
		// **DB 障害を not-found に丸めない** (#2799)。`Conversation` は #2799 で
		// raw DB error も返すようになったので、sentinel かどうかで分ける。
		if !errors.Is(err, note.ErrNoteNotFound) {
			return apierr.JSONInternalError(c)
		}
		return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_NOTE", "No such note.", "e1035875-9551-45ec-afa8-1ded1fcb53c8"))
	}
	// Conversation は非可視な祖先も raw に返すので、ここでまとめて判定して
	// 非可視 note を hideNote stub する (upstream packMany(_, me) の hideNote 挙動、
	// #1948-17)。note ID で突合する。
	visible := make(map[string]struct{}, len(notes))
	for _, n := range h.queryService.FilterVisible(viewer, notes) {
		visible[n.ID] = struct{}{}
	}
	hidden := make(map[string]struct{})
	byID := make(map[string]*model.Note, len(notes))
	for _, n := range notes {
		byID[n.ID] = n
		// 祖先は会話の形を保つため落とさず、退会した利用者のものは本文を伏せる。
		if _, ok := visible[n.ID]; !ok || (!viewerIsMod && notesfilter.IsDeletedLocalAuthor(n.User)) {
			hidden[n.ID] = struct{}{}
		}
	}
	packed := h.packManyWithoutHardMute(c.Request().Context(), notes, viewer)
	if len(hidden) > 0 {
		for i := range packed {
			if _, ok := hidden[packed[i].ID]; ok {
				entity.HideNoteEntity(&packed[i])
			}
		}
	}
	// 祖先の返信先・引用元に、退会したローカルの利用者のノートが埋め込まれる
	// ことがある。notes/show と同じく本文を伏せる (#4385)。
	if !viewerIsMod {
		for i := range packed {
			if n, ok := byID[packed[i].ID]; ok {
				notehide.HideDeletedLocalEmbeds(n, &packed[i])
			}
		}
	}
	return c.JSON(http.StatusOK, packed)
}

// BulkShow handles POST /api/notes.
//
// #2106 L4 / #2215: hybrid endpoint。upstream notes.ts は {local,reply,renote,withFiles,
// poll,limit,sinceId/untilId/sinceDate/untilDate} で public(visibility=public,
// localOnly=FALSE) note の一覧を時系列ページングする公開タイムライン的 endpoint。mk-go は
// 加えて独自拡張の noteIds bulk lookup も同 endpoint で受ける: noteIds 指定時は bulk
// (visibility filter 付き)、不在時は upstream 互換の public note 一覧を返す。これで
// misskey-js SDK の {local:true,limit:30} 呼び出しも、既存の {noteIds:[...]} 呼び出しも
// 両立する。
func (h *Handler) BulkShow(c *echo.Context) error {
	var req struct {
		NoteIDs []string `json:"noteIds"`
		// upstream notes.ts public-note timeline params (noteIds 不在時に使用)。
		Local     bool       `json:"local"`
		Reply     *bool      `json:"reply"`
		Renote    *bool      `json:"renote"`
		WithFiles *bool      `json:"withFiles"`
		Poll      *bool      `json:"poll"`
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	viewer := middleware.GetUser(c)

	// noteIds 指定時は mk-go 拡張の bulk lookup。visibility チェックを通して非公開ノートの
	// 漏洩を防ぐ。queryService 未配線時は fail-closed で空配列 (#509 / #505)。
	if len(req.NoteIDs) > 0 {
		if len(req.NoteIDs) > 100 {
			req.NoteIDs = req.NoteIDs[:100]
		}
		notes, err := h.noteRepo.FindManyByIDsWithUser(req.NoteIDs)
		if err != nil {
			// **DB の障害を空の一覧にしない** (#4666)。
			slog.Error("notes: load by ids failed", "err", err)
			return apierr.JSONInternalError(c)
		}
		if h.queryService == nil {
			return c.JSON(http.StatusOK, []any{})
		}
		notes = h.queryService.FilterVisible(viewer, notes)
		if !h.viewerIsModerator(viewer) {
			notes = notesfilter.ApplyDeletedLocalAuthors(notes)
		}
		// mk-go 独自の noteIds 経路にも、一覧側と同じ ugcVisibilityForVisitor の
		// 方針を掛ける (upstream には該当する経路が無い)。
		notes = h.filterVisitorUGC(viewer, notes)
		// ID を指定して引く経路は notes/show と同じ単体の取得なので、ハードミュートを掛けない。
		return c.JSON(http.StatusOK, h.packManyWithoutHardMute(c.Request().Context(), notes, viewer))
	}

	// noteIds 不在時は upstream notes.ts の public note 一覧。public note のみなので追加の
	// visibility filter は不要 (upstream も requireCredential:false)。未ログインの閲覧者
	// 向けの ugcVisibilityForVisitor は下で掛ける。
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	sinceID, untilID, cursorOK := id.NormalizeCursorIDFirst(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	// upstream notes.ts は未ログインの閲覧者に generateUgcVisibilityQueryForVisitor
	// を掛ける。`local` の条件 (`userHost IS NULL`) は local パラメータと同じなので
	// それを立てて SQL で絞る。
	local := req.Local
	if viewer == nil {
		policy := h.ugcVisibilityNow()
		if ugcvisibility.HidesAll(policy) {
			return c.JSON(http.StatusOK, []any{})
		}
		if policy == ugcvisibility.Local {
			local = true
		}
	}
	// ほかの一覧と同じく、meta が読めないときは素通しにせず 500 にする。
	blocked, err := h.blockedHosts()
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	notes, err := h.listPublicNotes(model.PublicNotesFilter{
		Local:     local,
		Reply:     req.Reply,
		Renote:    req.Renote,
		WithFiles: req.WithFiles,
		Poll:      req.Poll,
	}, blocked, limit, sinceID, untilID)
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("notes: list failed", "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, h.packMany(c.Request().Context(), notes, viewer))
}

// listPublicNotes returns up to limit notes of ListPublicNotes without those
// involving a blocked host. When the filter leaves the page short, it reads on
// (at most maxSearchRefills times).
//
// 空のページを返すと、クライアントは一覧の終わりと受け取って遡るのをやめるため。
func (h *Handler) listPublicNotes(filter model.PublicNotesFilter, blocked []string, limit int, sinceID, untilID string) ([]*model.Note, error) {
	out := []*model.Note{}
	page := searchPage{sinceID: sinceID, untilID: untilID}
	for attempt := 0; attempt <= maxSearchRefills; attempt++ {
		raw, err := h.noteRepo.ListPublicNotes(filter, limit, page.sinceID, page.untilID)
		if err != nil {
			// 読み足しの失敗で、集まっている分まで捨てない (続きは次のページで読める)。
			if len(out) > 0 {
				slog.Warn("notes: 公開ノートの一覧の読み足しに失敗しました", "err", err)
				return out, nil
			}
			return nil, err
		}
		out = append(out, notesfilter.ApplyBlockedHosts(raw, blocked)...)
		if len(out) >= limit {
			return out[:limit], nil
		}
		if len(raw) < limit {
			break
		}
		page = nextSearchPage(page, raw)
	}
	return out, nil
}

// packReferencedNote packs a single note referenced by a draft (reply/renote)
// for the viewer. upstream の `noteEntityService.pack(noteId, me, {skipHide:false})`
// に合わせ、(1) timeline の hard-mute drop は適用しない (upstream pack には
// hard-mute が無い)、(2) viewer が閲覧不可な note (followers 非フォロワー /
// specified 対象外) は entity.HideNoteEntity で本文を blank し isHidden を立てる
// (upstream shouldHideNote→hideNote)。draft は owner-only だが、replyId/renoteId に
// 任意の note ID を入れて非可視 note の本文を読み出す leak を塞ぐ (#1948-19)。
func (h *Handler) packReferencedNote(ctx context.Context, n *model.Note, viewer *model.User, detail bool) entity.NoteEntity {
	packed := h.entityPacker.PackNotes(ctx, []*model.Note{n}, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	h.fieldResolver().Apply(packed, viewer)
	h.noteHider.HideEmbeds(viewer, packed)
	out := packed[0]
	// queryService 未配線時は fail-closed で hide (= 検証不能なら隠す)。
	if h.queryService == nil || !h.queryService.CanSee(viewer, n) {
		entity.HideNoteEntity(&out)
	}
	// PackNotes は top-level を常に detail:true で pack する。draft の reply は
	// upstream で detail:false なので detail block (clippedCount/poll/myReaction/
	// nested reply/renote embed) を落とす (#2016。reactions 自体は detail 外で残す)。
	if !detail {
		out.ClippedCount = nil
		out.Poll = nil
		out.MyReaction = nil
		out.Reply = nil
		out.Renote = nil
	}
	return out
}

// packMany serializes a list of notes into NoteEntity objects.
// noteFieldResolver がファイル情報を解決して Files に含める。viewer が non-nil
// の場合、myReaction などの viewer 依存フィールドも解決する。
//
// Files / MyReaction / Poll の isVoted / Channel の解決は entity.NoteFieldResolver に切り出して
// あり、他の PackNotes 利用 handler (antennas / users / pinned 等) と共通化
// している (#426)。
//
// hardMutedWords の filter (#787) は、本家の frontend が `withHardMute` で
// 描画する一覧 (タイムライン、検索、メンションなど) に当たる endpoint だけで、
// PackNotes に渡す前に一括で適用する。viewer == nil / userRepo 未配線 /
// 規則無し のいずれも no-op に倒す best-effort 設計。
//
// **詳細画面が読む endpoint (children / replies / renotes / conversation /
// show-partial-bulk、noteIds を指定した notes) には掛けない** (#3369)。本家は
// そこを `MkNoteSub` などで描画し、ハードミュートしない。掛けると、ミュートの語を
// 含むノートの詳細画面で返信やリノートが 1 件も出なくなる。これらは
// packManyWithoutHardMute を使う。
//
// 注意: filter を意図的に bypass したい admin 系 path (例: モデレーション目的で
// 隠さず全件を見せたい / pinned notes 等) は本関数を経由せず (*entity.Packer).PackNotes
// を直接呼ぶ慣習。pinned (i/show, users/show) と i/favorites は upstream に
// 揃えて既に packMany を経由していない。
func (h *Handler) packMany(ctx context.Context, notes []*model.Note, viewer *model.User) []entity.NoteEntity {
	notes = notesfilter.ApplyHardMute(h.userRepo, viewer, notes, h.idGen)
	return h.packManyWithoutHardMute(ctx, notes, viewer)
}

// packManyWithoutHardMute is packMany without the hardMutedWords filter, for
// the endpoints the note detail view reads (see packMany).
func (h *Handler) packManyWithoutHardMute(ctx context.Context, notes []*model.Note, viewer *model.User) []entity.NoteEntity {
	out := h.entityPacker.PackNotes(ctx, notes, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	h.fieldResolver().Apply(out, viewer)
	h.noteHider.HideEmbeds(viewer, out)
	return out
}

// fieldResolver returns the shared NoteFieldResolver the handler was built
// with. A nil resolver is a no-op (its methods accept a nil receiver).
func (h *Handler) fieldResolver() *entity.NoteFieldResolver {
	return h.noteFieldResolver
}

// PackForEmbed packs a note for the anonymous embed page (#2389).
//
// viewer は nil 固定。埋め込みは認証を伴わないので、閲覧者依存のフィールドを
// 解決してはいけない。packReferencedNote を経由するのは、可視性の判断を
// **既存の 1 箇所に寄せる**ため。ここで独自に判定を書くと、CanSee /
// HideEmbeds に後から入る修正が embed だけ取り残される。
//
// viewer=nil のとき queryService.CanSee は public / home 以外を false にし、
// HideEmbeds は renote / reply の埋め込みを同じ深さで gate する。
func (h *Handler) PackForEmbed(ctx context.Context, n *model.Note) entity.NoteEntity {
	return h.packReferencedNote(ctx, n, nil, true)
}
