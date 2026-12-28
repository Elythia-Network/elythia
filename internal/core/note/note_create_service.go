// Package note provides core business logic services for notes.
package note

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	apmfm "github.com/elythia-network/elythia/internal/activitypub/mfm"
	"github.com/elythia-network/elythia/internal/bgwork"
	corelocalfederation "github.com/elythia-network/elythia/internal/core/localfederation"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/emojicode"
	"github.com/elythia-network/elythia/internal/misc/hashtag"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
	"github.com/elythia-network/elythia/internal/misc/jsstr"
	"github.com/elythia-network/elythia/internal/misc/keyword"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"

	corechannel "github.com/elythia-network/elythia/internal/core/channel"
	"github.com/elythia-network/elythia/internal/core/role"

	"github.com/elythia-network/mfm"
	"gorm.io/gorm"
)

// featured ランキング更新の sampling rate / note 年齢上限 (upstream
// NoteCreateService.incRenoteCount と同値)。renote は score=5。
const (
	featuredSampleRate = 0.3
	featuredMaxNoteAge = 3 * 24 * time.Hour
)

// Errors returned by NoteCreateService.
var (
	// ErrNoteContentRequired is returned when text, fileIds, renoteId and poll are all empty.
	ErrNoteContentRequired = errors.New("text, fileIds, or renoteId is required")
	// ErrReplyTargetNotFound is returned when the replyId references a missing note.
	ErrReplyTargetNotFound = errors.New("reply target not found")
	// ErrRenoteTargetNotFound is returned when the renoteId references a missing note.
	ErrRenoteTargetNotFound = errors.New("renote target not found")
	// ErrCannotReplyToInvisibleNote is returned when the replier cannot see the reply target.
	ErrCannotReplyToInvisibleNote = errors.New("cannot reply to this note")
	// ErrCannotRenoteInvisibleNote is returned when the renoter cannot see the renote target.
	ErrCannotRenoteInvisibleNote = errors.New("cannot renote this note")
	// ErrChannelNotFound is returned when the channelId references a missing
	// (or archived) channel. It is the same value as channel.ErrChannelNotFound
	// so that a ChannelHook can report not-found without importing core/note.
	//
	// hook が返すエラーのうち not-found だけを NO_SUCH_CHANNEL にし、DB 障害は
	// そのまま返すために同一の値にしてある (#2792)。core/channel は core/role
	// 経由で core/note から到達されるので、逆向きに core/note を import できない。
	ErrChannelNotFound = corechannel.ErrChannelNotFound
	// ErrCannotRenoteToAPureRenote is returned when the renote target is a pure
	// renote (renote of another note with no original content). Misskey disallows
	// renoting a pure renote to avoid redundant propagation chains.
	ErrCannotRenoteToAPureRenote = errors.New("cannot renote a pure renote")
	// ErrCannotReplyToAPureRenote is returned when the reply target is a pure renote.
	ErrCannotReplyToAPureRenote = errors.New("cannot reply to a pure renote")
	// ErrCannotReplyToSpecifiedVisibility is returned when replying to a
	// "specified" visibility note with a wider visibility (non-specified).
	ErrCannotReplyToSpecifiedVisibility = errors.New("cannot reply to specified visibility note with extended visibility")
	// ErrYouHaveBeenBlocked is returned when the target user (reply/renote target)
	// has blocked the actor.
	ErrYouHaveBeenBlocked = errors.New("you have been blocked by the target user")
	// ErrCannotCreateAlreadyExpiredPoll is returned when poll.ExpiresAt is in
	// the past at creation time.
	ErrCannotCreateAlreadyExpiredPoll = errors.New("poll is already expired")
	// ErrNoSuchFile is returned when one or more fileIds reference missing files.
	ErrNoSuchFile = errors.New("some files are not found")
	// ErrCannotRenoteOutsideOfChannel is returned when the renote target belongs
	// to a channel that disallows renoting outside of its context.
	ErrCannotRenoteOutsideOfChannel = errors.New("cannot renote outside of channel")
	// ErrContainsProhibitedWords is returned when the note text contains a word
	// in meta.prohibitedWords.
	ErrContainsProhibitedWords = errors.New("note contains prohibited words")
	// ErrContainsTooManyMentions is returned when the note exceeds the role
	// policy's mentionLimit.
	ErrContainsTooManyMentions = errors.New("note contains too many mentions")
	ErrFederationDisabled      = corelocalfederation.ErrFederationDisabled
)

// CreateInput is the input parameter for CreateService.Create.
type CreateInput struct {
	User               *model.User
	Text               *string
	CW                 *string
	Visibility         model.NoteVisibility
	VisibleUserIDs     []string
	LocalOnly          bool
	ReactionAcceptance *string
	FileIDs            []string
	ReplyID            *string
	RenoteID           *string
	ChannelID          *string
	Poll               *PollInput
	// NoExtract* suppress automatic mention/hashtag/emoji extraction from text.
	// upstream notes/create.ts は apMentions/apHashtags/apEmojis に [] を渡して
	// 抽出を抑止する (= 主に AP inbox / bridge 経由の二重抽出防止、#1538)。
	NoExtractMentions bool
	NoExtractHashtags bool
	NoExtractEmojis   bool
	// BeforeInsert runs after every check and right before the note row is
	// written, with the ID the note will be stored under. An error aborts the
	// creation and is returned as is. nil で何もしない。
	//
	// プラグインが配送先の条件を保存するのに使う (#4199)。保存の
	// 後に書くと、条件が書かれる前に配送が走りうる。
	BeforeInsert func(noteID string) error
}

// PollInput represents the poll part of a create note input.
type PollInput struct {
	Choices   []string
	Multiple  bool
	ExpiresAt *time.Time
}

// TimelineFanoutHook is invoked after a note has been persisted so that the
// timeline subsystem can deliver the note to interested feeds. パッケージ間の
// 循環依存を避けるためinterfaceで受け取る (実装は core/timeline)。
type TimelineFanoutHook interface {
	OnNoteCreated(note *model.Note, author *model.User)
}

// NotificationHook is invoked after a note has been persisted so that the
// notification subsystem can create notification entries for mentions, replies,
// renotes, etc. パッケージ間の循環依存を避けるためinterfaceで受け取る。
type NotificationHook interface {
	OnNoteCreated(note *model.Note, author *model.User, replyTarget, renoteTarget *model.Note)
}

// FederationHook is invoked after a note has been persisted so that the
// ActivityPub layer can deliver the note to remote followers.
// パッケージ間の循環依存を避けるためinterfaceで受け取る (実装は core/federation)。
type FederationHook interface {
	OnNoteCreated(note *model.Note, author *model.User)
}

// ChannelHook is invoked when a note is posted to a channel so the channel
// service can validate existence ahead of insertion and bump counters / the
// last-noted timestamp afterwards. パッケージ間の循環依存を避けるため
// interface で受け取る (実装は core/channel)。
type ChannelHook interface {
	// EnsureChannelExists is called before insertion. Returning a non-nil
	// error aborts the note creation.
	EnsureChannelExists(channelID string) error
	// OnNotePosted is called after the note row has been persisted. noteID
	// / authorID are passed so the hook can count the author into the
	// channel's usersCount on their first post.
	OnNotePosted(channelID, noteID, authorID string)
}

// AntennaHook is invoked after a note has been persisted so antenna service
// can fan it out into matching antenna timelines. パッケージ間の循環依存を
// 避けるため interface で受け取る (実装は core/antenna)。
type AntennaHook interface {
	OnNoteCreated(note *model.Note, author *model.User)
}

// IndexHook is invoked after a note has been persisted (or deleted) so the
// search subsystem can update its full-text index. 失敗してもメイン処理に
// 影響させたくないため、戻り値は捨てる前提のベストエフォート呼び出し。
// パッケージ間の循環依存を避けるため interface で受け取る (実装は core/search)。
type IndexHook interface {
	OnNoteCreated(note *model.Note)
	OnNoteDeleted(note *model.Note)
}

// ChartHook is invoked after a note has been persisted so the chart
// subsystem can fan the event into NotesChart, PerUserNotesChart,
// InstanceChart and ActiveUsersChart. パッケージ間の循環依存を避ける
// ため interface で受け取る (実装は core/chart/charthook)。
//
// federation 経由のリモートノートに対しては同 shape の interface
// `core/federation.NoteChartHook` が processor.handleCreate /
// handleAnnounce 側で同じ役目を果たす (#1156)。命名が分かれているのは
// federation パッケージ内に既存の `ChartHook` (= 新規 remote user 用、
// OnRemoteUserCreated) があるため。配線対象は同じ `charthook.Hooks` 集約で、
// router.go から両 setter (note.SetChartHook / federation.SetNoteChartHook)
// に渡される。
type ChartHook interface {
	OnNoteCreated(note *model.Note)
}

// HashtagHook is invoked after a note has been persisted so the hashtag
// subsystem can record mentionedUsersCount and its users (hashtag_user) (#680, #4333)。
// 各 tag に対して per-user dedup された upsert を実行する。失敗は best-effort
// で握り潰す (note 作成自体は成功扱い)。
//
// 実装契約 (#719): OnNoteCreated は **non-blocking** でなければならず、
// repo 書き込みが必要な場合は実装側で goroutine を起こすこと。caller
// (note_create_service / federation/resolver) は他 hook と異なり safeGo で
// wrap せず直接呼び出すので、panic recovery も実装側の責務。本 contract は
// federation 経路で tag 数 N に比例して inbox drain time が直列化する退行を
// 構造的に防ぐためにある。
type HashtagHook interface {
	OnNoteCreated(note *model.Note, author *model.User)
}

// WebhookHook is invoked after a note has been persisted so that user
// webhooks subscribed to `note` / `reply` / `renote` / `mention` events can
// deliver the packed note to external endpoints. 循環依存を避けるため
// interface で受け取る (実装は core/webhook)。
type WebhookHook interface {
	OnNoteCreated(note *model.Note, author *model.User, replyTarget, renoteTarget *model.Note)
}

// MainStreamPublisher emits real-time events to a single target user's `main`
// WebSocket channel. Used here to deliver `reply`, `renote`, and `mention`
// events so the frontend can reflect note-creation interactions immediately.
// 循環依存を避けるためinterfaceで受け取る(実装はinternal/stream)。
type MainStreamPublisher interface {
	PublishMainEvent(userID, eventType string, body any)
}

// SilencingProvider reports whether a user has been silenced by their role
// policies (= canPublicNote=false). When wired, CreateService demotes
// `visibility=public` notes from non-channel posts to `home` to match
// upstream Misskey TS NoteCreateService behaviour (#1024). 循環依存を避ける
// ため interface で受け取り、実装は core/role.Service が提供する。
type SilencingProvider interface {
	IsSilenced(userID string) bool
}

// CreateService provides note creation logic.
type CreateService struct {
	// background は作成後のベストエフォートフックを起動する箱 (#3661)。
	// 世代の停止で待つ。nil なら素の goroutine で起動する (テスト)。
	background              *bgwork.Group
	noteRepo                repository.NoteRepository
	localFederationObserver activitypub.LocalFederationObserver
	localFederationLocker   interface {
		WithLockedUser(userID string, fn func(tx *gorm.DB, user *model.User) error) error
	}
	// rolePolicyProvider は mentionLimit の gate に使う (#2321)。nil なら
	// DefaultMentionLimit にフォールバックする。
	rolePolicyProvider role.PolicyProvider
	// emojiFinder は本文の絵文字名を集めるときに使う (#4604)。
	emojiFinder   emojicode.Finder
	pollRepo      repository.PollRepository
	followingRepo repository.FollowingRepository
	idGen         id.Generator
	// entityPacker は main stream へ流す投稿を包む依存を持つ (#3790)。
	entityPacker *entity.Packer
	fanoutHook   TimelineFanoutHook
	// materializer はリレー由来で DB に無い返信 / renote 対象を昇格させる
	// (#2332)。note.replyId / renoteId は note への外部キーなので、行が無いと
	// INSERT が失敗する。
	materializer        NoteMaterializer
	notificationHook    NotificationHook
	federationHook      FederationHook
	channelHook         ChannelHook
	antennaHook         AntennaHook
	indexHook           IndexHook
	chartHook           ChartHook
	hashtagHook         HashtagHook
	noteEventPub        NoteEventPublisher
	editFederationHook  EditFederationHook
	webhookHook         WebhookHook
	mainStreamPublisher MainStreamPublisher
	userRepo            repository.UserRepository
	blockingRepo        repository.BlockingRepository
	driveFileRepo       repository.DriveFileRepository
	metaRepo            repository.MetaRepository
	channelRepo         repository.ChannelRepository
	silencingProvider   SilencingProvider
	threadMuteRepo      repository.NoteThreadMutingRepository
	featuredRanking     FeaturedRanking
	// randFn は featured ランキング更新の 30% sampling 用。テストで固定する。
	randFn func() float64
	// localHost は自インスタンスのホスト (idnhost.Puny 済み)。`@user@<自ホスト>`
	// をローカルの利用者として解決するのに使う。空なら判定しない。
	localHost string
	// remoteUserResolver は DB に無いリモートの利用者へのメンションを
	// WebFinger で解決する。nil なら DB の照合だけにする。
	remoteUserResolver RemoteUserResolver
	// remoteMentionTimeout overrides defaultRemoteMentionFetchTimeout (tests).
	remoteMentionTimeout time.Duration
	// hookSlotsは作成後のベストエフォートフックの同時実行の枠(#3780)。
	// NewCreateServiceが既定の枠で作り、組み立てのときにSetHookConcurrencyで
	// 設定の数に作り直す。
	hookSlots *hookSlots
}

func (s *CreateService) SetLocalFederationObserver(observer activitypub.LocalFederationObserver) {
	s.localFederationObserver = observer
}

// SetLocalFederationLocker serializes note insertion with federation status
// changes so a stale ON snapshot cannot create a remotely visible note while
// the account is being turned OFF.
func (s *CreateService) SetLocalFederationLocker(locker interface {
	WithLockedUser(userID string, fn func(tx *gorm.DB, user *model.User) error) error
}) {
	s.localFederationLocker = locker
}

// RemoteUserResolver resolves a remote `username@host` that is not in the DB
// yet by WebFinger + actor fetch, upserting the user row. 循環依存を避けるため
// interface で受け取る (実装は core/federation.RemoteUserResolver)。
type RemoteUserResolver interface {
	ResolveByUsernameHost(username, host string) (*model.User, error)
}

// RemoteUserResyncer is implemented by a RemoteUserResolver that re-syncs a
// stored remote user whose data is older than 24 hours, as upstream
// RemoteUserResolveService.resolveUser does for a user found in the DB.
type RemoteUserResyncer interface {
	// NeedsResync reports whether ResyncIfStale would contact the remote server.
	NeedsResync(u *model.User) bool
	ResyncIfStale(u *model.User) (*model.User, error)
}

// SetRemoteUserResolver wires the resolver used to fetch mentioned remote
// users that are not in the DB, as upstream RemoteUserResolveService.resolveUser
// does. nil keeps mention resolution DB-only.
func (s *CreateService) SetRemoteUserResolver(r RemoteUserResolver) {
	s.remoteUserResolver = r
}

// FeaturedRanking abstracts the engagement ranking store (#1687). 循環依存回避の
// ため narrow interface で受け取る (実装は core/featured.Service)。renote は
// renote 対象 note の global / in-channel / per-user ranking を boost する。
type FeaturedRanking interface {
	UpdateGlobalNotesRanking(ctx context.Context, noteID string, score float64) error
	UpdateInChannelNotesRanking(ctx context.Context, channelID, noteID string, score float64) error
	UpdatePerUserNotesRanking(ctx context.Context, userID, noteID string, score float64) error
}

// SetFeaturedRanking wires the engagement ranking store so renotes boost the
// renoted note's featured ranking (#1687). nil 注入時 (= 未配線 / test) は skip。
func (s *CreateService) SetFeaturedRanking(r FeaturedRanking) {
	s.featuredRanking = r
	if s.randFn == nil {
		s.randFn = rand.Float64
	}
}

// SetUserRepo attaches a UserRepository for resolving mention usernames to IDs.
func (s *CreateService) SetUserRepo(r repository.UserRepository) {
	s.userRepo = r
}

// SetEmojiFinder attaches the lookup of the local custom emoji, with which an
// emoji code directly followed by a letter or digit is collected as an emoji
// (#4604). nil keeps such a code as text.
func (s *CreateService) SetEmojiFinder(f emojicode.Finder) {
	s.emojiFinder = f
}

// noteParser returns the parser for the text, CW and poll choices of a note by
// a local user. Mentions, hashtags and emoji codes are taken with this one
// parser: an emoji can turn the text after it into a URL, so taking them with
// different options would notify a user whom the note only shows inside a URL.
// An error is a failed emoji lookup.
func (s *CreateService) noteParser(text, cw *string, choices []string) (mfm.Parser, error) {
	texts := make([]string, 0, 2+len(choices))
	if text != nil {
		texts = append(texts, *text)
	}
	if cw != nil {
		texts = append(texts, *cw)
	}
	p, err := emojicode.ParserFor(s.emojiFinder, append(texts, choices...)...)
	if err != nil {
		return p, fmt.Errorf("look up the emoji of a note: %w", err)
	}
	return p, nil
}

// collectNoteEmojis returns the custom emoji names in the text, CW and poll
// choices of a note.
func collectNoteEmojis(parser mfm.Parser, text, cw *string, choices []string) []string {
	texts := make([]string, 0, 2+len(choices))
	if text != nil {
		texts = append(texts, *text)
	}
	if cw != nil {
		texts = append(texts, *cw)
	}
	return parser.CollectEmojiCodes(append(texts, choices...)...)
}

// SetLocalHost sets this instance's own host (`config.url` authority) so a
// mention such as `@alice@<this host>` resolves to the local user, as upstream
// RemoteUserResolveService.resolveUser does.
func (s *CreateService) SetLocalHost(host string) {
	s.localHost = ""
	if host != "" {
		s.localHost = idnhost.Puny(host)
	}
}

// SetRolePolicyProvider wires role-policy lookup so note creation honours the
// per-user `mentionLimit` policy (#2321). nil (未配線 / test) のときは
// DefaultMentionLimit にフォールバックする。
func (s *CreateService) SetRolePolicyProvider(p role.PolicyProvider) {
	s.rolePolicyProvider = p
}

// SetThreadMutingRepo attaches a NoteThreadMutingRepository so reply/mention
// main-stream events are suppressed for recipients who thread-muted the thread,
// matching upstream NoteCreateService (#1954). nil disables the gate.
func (s *CreateService) SetThreadMutingRepo(r repository.NoteThreadMutingRepository) {
	s.threadMuteRepo = r
}

// SetChannelRepo attaches a ChannelRepository for the "renote outside of
// channel" rule evaluation. Required alongside ChannelHook for strict checks.
func (s *CreateService) SetChannelRepo(r repository.ChannelRepository) {
	s.channelRepo = r
}

// NewCreateService creates a new CreateService.
// followingRepo は省略可 (nil)。指定された場合、followers可視性ノートへの
// reply/renoteで閲覧権限を厳格にチェックする。
// fanoutHookも省略可 (nil)。設定されていればnote作成成功時にコールバックされる。
//
// background is the group the best-effort hooks run in, so stopping the
// server generation waits for them (#3661). entityPacker packs the notes
// published to the main stream (#3790). blockingRepo detects reply / renote
// block violations, metaRepo detects sensitive and prohibited words,
// silencingProvider demotes public notes of `canPublicNote=false` users to
// `home` (#1024) and driveFileRepo validates fileIds. A nil gate dependency
// skips its check (tests).
//
// どれも無いと黙って劣化する (世代を止めても投稿後のhookのgoroutineを待たない /
// main stream の投稿のメディアの URL を media proxy を通さずに返す / **自分を
// ブロックしている**相手への返信・引用が通る。判定は
// `checkBlocked(t.UserID, in.User.ID)` / meta のセンシティブワードと禁止ワードが
// 効かない / silenced な利用者の public 投稿が home へ降格されない / 他人の drive
// file ID を `fileIds` に指定して自分の note に貼れる (IDOR)) ので、構築子の必須の
// 引数で受ける (#3825)。
func NewCreateService(
	noteRepo repository.NoteRepository,
	pollRepo repository.PollRepository,
	idGen id.Generator,
	followingRepo repository.FollowingRepository,
	background *bgwork.Group,
	entityPacker *entity.Packer,
	blockingRepo repository.BlockingRepository,
	metaRepo repository.MetaRepository,
	silencingProvider SilencingProvider,
	driveFileRepo repository.DriveFileRepository,
) *CreateService {
	return &CreateService{
		noteRepo:          noteRepo,
		pollRepo:          pollRepo,
		followingRepo:     followingRepo,
		idGen:             idGen,
		background:        background,
		entityPacker:      entityPacker,
		blockingRepo:      blockingRepo,
		metaRepo:          metaRepo,
		silencingProvider: silencingProvider,
		driveFileRepo:     driveFileRepo,
		hookSlots:         newHookSlots(0),
	}
}

// SetHookConcurrency sets how many best-effort hooks of each kind may run at
// once. n <= 0 selects the default (GOMAXPROCS * defaultHookConcurrencyFactor).
//
// **組み立てのときに1度だけ呼ぶこと。** 投稿を受け付けた後で差し替えると、
// 古い枠を掴んだgoroutineと新しい枠を掴んだgoroutineが別々に数えられ、
// その間だけ上限を超えて走る。
func (s *CreateService) SetHookConcurrency(n int) {
	s.hookSlots = newHookSlots(n)
	// ログは設定から作り直すここでだけ出す。NewCreateServiceが作る既定の枠でも
	// 出すと、1つの世代で既定の値と設定の値の2行が並ぶ。
	slog.Debug("note hook concurrency configured", "perKind", s.hookSlots.perKind(), "kinds", int(hookKindCount))
}

// HookConcurrency returns how many best-effort hooks of each kind may run at
// once.
func (s *CreateService) HookConcurrency() int { return s.hookSlots.perKind() }

// SetFanoutHook attaches a TimelineFanoutHook to be invoked on note creation.
// 後付けセッターにすることで、Wireのような循環依存問題を起こさず、テストでも
// 簡単に差し替え可能にする。
func (s *CreateService) SetFanoutHook(h TimelineFanoutHook) {
	s.fanoutHook = h
}

// SetNotificationHook attaches a NotificationHook invoked on note creation.
func (s *CreateService) SetNotificationHook(h NotificationHook) {
	s.notificationHook = h
}

// SetFederationHook attaches a FederationHook invoked on note creation.
func (s *CreateService) SetFederationHook(h FederationHook) {
	s.federationHook = h
}

// SetChannelHook attaches a ChannelHook invoked when a note is posted to a
// channel. nil 渡しは無効化と同義。
func (s *CreateService) SetChannelHook(h ChannelHook) {
	s.channelHook = h
}

// SetAntennaHook attaches an AntennaHook invoked after note creation so the
// antenna service can fan the note out into matching antenna timelines.
func (s *CreateService) SetAntennaHook(h AntennaHook) {
	s.antennaHook = h
}

// SetIndexHook attaches an IndexHook invoked after note creation so the
// search backend can index the new note.
func (s *CreateService) SetIndexHook(h IndexHook) {
	s.indexHook = h
}

// SetChartHook attaches a ChartHook invoked after note creation so the
// chart subsystem can record the event in the relevant time series.
func (s *CreateService) SetChartHook(h ChartHook) {
	s.chartHook = h
}

// SetWebhookHook attaches a WebhookHook invoked after note creation so that
// user webhooks subscribed to note / reply / renote / mention events can fire.
func (s *CreateService) SetWebhookHook(h WebhookHook) {
	s.webhookHook = h
}

// SetHashtagHook attaches a HashtagHook invoked after note creation so the
// hashtag subsystem can update per-tag mentionedUsersCount / userIds (#680)。
func (s *CreateService) SetHashtagHook(h HashtagHook) {
	s.hashtagHook = h
}

// SetMainStreamPublisher attaches a publisher used to emit `reply`, `renote`,
// and `mention` events to the main channel. Optional — nil disables emit.
func (s *CreateService) SetMainStreamPublisher(p MainStreamPublisher) {
	s.mainStreamPublisher = p
}

// Create creates a new note. It returns the persisted note (with the User
// relation preloaded when possible).
func (s *CreateService) Create(in CreateInput) (*model.Note, error) {
	if in.User == nil {
		return nil, errors.New("user is required")
	}

	// #2106 L33: upstream NoteCreateService は text を trim し、trim 後が空なら null に正規化
	// してから content-less 判定・保存を行う。先頭/末尾空白を upstream と同じく除去して
	// 保存値・AP 配送値を揃える。削る空白は JavaScript の trim と同じにする。
	// strings.TrimSpace は U+0085 を削り U+FEFF を削らないので、本家と保存値や
	// content-less の判定が分かれた (#3884)。
	if in.Text != nil {
		trimmed := jsstr.Trim(*in.Text)
		if trimmed == "" {
			in.Text = nil
		} else {
			in.Text = &trimmed
		}
	}

	// notes/createのバリデーション: text/fileIds/renoteId/poll のいずれかが必須。
	// upstream create.ts の JSON schema は renoteId/fileIds/mediaIds/poll が
	// すべて null のときだけ text を required にするので、アンケートだけの
	// 投稿 (text なし) も有効なコンテンツとして通す。
	if (in.Text == nil || *in.Text == "") && in.RenoteID == nil && len(in.FileIDs) == 0 && in.Poll == nil {
		return nil, ErrNoteContentRequired
	}

	visibility := in.Visibility
	if visibility == "" {
		visibility = model.NoteVisibilityPublic
	}
	// localOnly は renote / reply 対象が local-only のとき伝播させる (#1849 / #1855)。
	localOnly := in.LocalOnly

	// reply/renote 先を取得する。reply 先の channel を継承する re-scoping (#1859) と
	// channel-force / silencing が effective channel に依存するため、channel 判定より
	// 前に fetch する。fetch error は後段の validation block で報告するので、報告順
	// (renote → reply) は変わらない。ReplyID / RenoteID の fetch は独立なので並列に
	// 走らせる (#300 2-5)。
	var (
		replyTarget, renoteTarget *model.Note
		replyFetchErr             error
		renoteFetchErr            error
	)
	{
		var wg sync.WaitGroup
		if in.ReplyID != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				replyTarget, replyFetchErr = s.noteRepo.FindByIDWithUser(*in.ReplyID)
				if s.materializeIfMissing(*in.ReplyID, replyFetchErr) {
					replyTarget, replyFetchErr = s.noteRepo.FindByIDWithUser(*in.ReplyID)
				}
			}()
		}
		if in.RenoteID != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				renoteTarget, renoteFetchErr = s.noteRepo.FindByIDWithUser(*in.RenoteID)
				if s.materializeIfMissing(*in.RenoteID, renoteFetchErr) {
					renoteTarget, renoteFetchErr = s.noteRepo.FindByIDWithUser(*in.RenoteID)
				}
			}()
		}
		wg.Wait()
	}
	hasRemoteActionTarget := false
	if in.User != nil && in.User.IsLocal() {
		for _, target := range []*model.Note{replyTarget, renoteTarget} {
			if target == nil || target.UserHost == nil || *target.UserHost == "" {
				continue
			}
			hasRemoteActionTarget = true
			break
		}
		// Production note insertion is checked again against the locked row
		// below. Keep the cached check only for legacy callers without the locker.
		if hasRemoteActionTarget && s.localFederationLocker == nil && s.localFederationObserver != nil && !s.localFederationObserver.IsExternallyAvailable(in.User) {
			return nil, ErrFederationDisabled
		}
	}

	// effective channel を決める (#1859):
	//   - 空文字 channelId は不正入力なので非 channel に正規化する (part 2)。
	//   - reply がある場合は upstream NoteCreateService:444-458 ("reply は対象の
	//     スコープに合わせる") に倣い reply 先の channel を継承する (part 1)。これにより
	//     channel 外への reply は channel を外れ、channel note への reply は同 channel に
	//     入る。specifiedChannelID は user 指定 channel の存在検証専用に別途保持する。
	specifiedChannelID := normalizeChannelID(in.ChannelID)
	effectiveChannelID := specifiedChannelID
	if replyTarget != nil {
		effectiveChannelID = normalizeChannelID(replyTarget.ChannelID)
	}

	// channel note は upstream NoteCreateService:463-465 と同じく visibility=public /
	// localOnly=true を強制し、visibleUserIds を空にする (channel 機構が露出範囲を
	// 管理するため、#1855)。re-scope 後の effective channel で判定する。
	isChannelNote := effectiveChannelID != nil
	if isChannelNote {
		visibility = model.NoteVisibilityPublic
		localOnly = true
	}

	// canPublicNote=false の user が channel 外の public note を投げた場合、
	// upstream Misskey TS の NoteCreateService と同様に visibility を home
	// に降格する (silencing)。連合互換性のため reject ではなく降格扱い (=
	// 投稿は成功するが timeline 表出範囲だけ絞られる)。channel 内の note は
	// channel 機構自体が露出範囲を管理するので降格しない (#1024)。
	//
	// channel 判定は upstream の `data.channel == null` に対応する effectiveChannelID
	// (空文字正規化 + reply 継承済、#1859) を使う。channel note は上で public 強制
	// 済なのでこの gate は実質 channel 外の note にだけ効く。
	if visibility == model.NoteVisibilityPublic && effectiveChannelID == nil {
		if s.silencingProvider != nil && s.silencingProvider.IsSilenced(in.User.ID) {
			visibility = model.NoteVisibilityHome
		}
	}

	// meta を 1 度だけ fetch して sensitive / prohibited 両 check に reuse
	// (PR #1107 perf bundle)。旧版は両 helper が独立に Fetch を呼んでいて L1
	// cache cold な環境では note 作成あたり 2 round-trip 発生していた。Fetch
	// 失敗は両 helper とも fail-open (返り値 nil 扱いで素通し) なので、ここ
	// でも error は捨てて meta=nil で先に進む = 振る舞いは旧版と完全一致。
	var meta *model.Meta
	if s.metaRepo != nil {
		if m, err := s.metaRepo.Fetch(); err == nil {
			meta = m
		}
	}

	// センシティブ語と禁止語の両方で使う。本文の解析を 1 回で済ませる (#4585)。
	keywordFields := apmfm.NewKeywordFields(in.Text, in.CW)
	// meta.sensitiveWords にマッチする text / CW を持つ public note は home に
	// 降格する (upstream Misskey TS NoteCreateService.ts:467-471 と同一挙動 +
	// PR #1106 で CW/text 独立 check に強化済)。channel 内は降格対象外
	// (上の silencing と同じ理由)。投稿は成功するが public timeline /
	// federation broadcast から外れる effect で、admin が設定したセンシティブ
	// ワード設定が実機で効くようにする (drop-in regression fix)。upstream と
	// 同じく filter は `/regex/flags` または space 区切り AND match。
	if visibility == model.NoteVisibilityPublic && effectiveChannelID == nil {
		if matchesSensitiveWords(meta, keywordFields) {
			visibility = model.NoteVisibilityHome
		}
	}

	// 検証の順は本家に揃える (#3330): NoteCreateService.fetchAndCreate のファイル →
	// 引用 (renote) → 返信 → 投票の期限 → チャンネル、続いて create の禁止語 →
	// メンション数。複数の誤りを含む投稿で返すエラーが本家と同じになる。以前は
	// 禁止語とメンション数を先に見ていたので、DB で解決したメンションだけで上限を
	// 超える投稿は、返信先が無い・ファイルが無いなどの誤りより先に
	// CONTAINS_TOO_MANY_MENTIONS になっていた。

	// fileIdsのうち存在しないIDがあれば弾く
	if err := s.checkFileIDs(in.User.ID, in.FileIDs); err != nil {
		return nil, err
	}

	if in.RenoteID != nil {
		if renoteFetchErr != nil {
			// **DB 障害を not-found に丸めない** (#2799、reply 側と同じ)。
			if !repository.IsNotFound(renoteFetchErr) {
				return nil, renoteFetchErr
			}
			return nil, ErrRenoteTargetNotFound
		}
		t := renoteTarget
		// 退会したローカルの利用者のノートは、無いノートと同じに扱う (#4385)。
		// 行が残るので、ここで止めないと引用した投稿の応答 (createdNote.renote) に
		// 本文が入り、連合にも配られる。本家ではノートが消えているので同じ
		// エラーになる。
		if authorDeletedLocally(t) {
			return nil, ErrRenoteTargetNotFound
		}
		// 可視性チェックを先に行う (Devin review #270 — 情報漏洩防止)。
		if !CanSeeNote(in.User, t, s.followingRepo) {
			return nil, ErrCannotRenoteInvisibleNote
		}
		// renote 対象の可視性 gate (upstream NoteCreateService、#1821)。CanSeeNote は
		// follower なら他人の followers note でも true を返すため、それだけだと
		// followers 限定 note を renote 経由で公開 TL / 連合へ漏洩させられる。
		// upstream は follow 関係を問わず「他人の followers note」と「(自分のもの
		// 含む) specified note」を無条件 reject する。
		if t.Visibility == model.NoteVisibilityFollowers && t.UserID != in.User.ID {
			return nil, ErrCannotRenoteInvisibleNote
		}
		if t.Visibility == model.NoteVisibilitySpecified {
			return nil, ErrCannotRenoteInvisibleNote
		}
		// 拒否を通過した renote 対象の可視性に応じて renote 自身の可視性を調整する
		// (upstream NoteCreateService の switch、#1849)。silencing/sensitive 降格の
		// 後に走らせるのは upstream と同順。
		switch t.Visibility {
		case model.NoteVisibilityHome:
			// home 対象を public で renote したら home に降格 (home 以下のみ可)。
			if visibility == model.NoteVisibilityPublic {
				visibility = model.NoteVisibilityHome
			}
		case model.NoteVisibilityFollowers:
			// ここに来るのは自分の followers note のみ (他人は上で reject)。upstream
			// #15961: public / home の引用のみ followers に降格し、ユーザーが選んだより
			// 狭い可視性 (specified / direct / followers) は維持する。
			if visibility == model.NoteVisibilityPublic || visibility == model.NoteVisibilityHome {
				visibility = model.NoteVisibilityFollowers
			}
		}
		// local-only な対象を renote したら local-only にする (channel 外のみ、
		// upstream `data.renote.localOnly && data.channel == null`)。
		if t.LocalOnly && effectiveChannelID == nil {
			localOnly = true
		}
		// pure renoteを更にrenoteするのは禁止 (TS: isRenote && !isQuote)
		if IsPureRenote(t) {
			return nil, ErrCannotRenoteToAPureRenote
		}
		// renote対象のユーザーに block されていたら拒否
		if t.UserID != in.User.ID {
			if err := s.checkBlocked(t.UserID, in.User.ID); err != nil {
				return nil, err
			}
		}
		// チャンネル外への renote 可否: 対象がチャンネル note で、ユーザー指定の
		// channel が対象と異なる (= チャンネル外への転送) 場合は channel の
		// allowRenoteToExternal を確認する。upstream は本 gate を createNote
		// wrapper で **re-scope 前の data.channelId** で評価するため、reply 継承後の
		// effectiveChannelID ではなく specifiedChannelID (= 正規化した user 指定) を
		// 使う (#1859 review)。
		if t.ChannelID != nil && !sameChannel(t.ChannelID, specifiedChannelID) {
			if err := s.checkRenoteOutsideOfChannel(*t.ChannelID); err != nil {
				return nil, err
			}
		}
	}

	// reply/renote 先の取得 (FindByIDWithUser) は visibility 決定のため上方へ移動済。
	// ここでは取得済みの replyTarget / renoteTarget を validation に使う。報告順は
	// 本家 fetchAndCreate と同じ renote → reply。
	if in.ReplyID != nil {
		if replyFetchErr != nil {
			// **DB 障害を not-found に丸めない** (#2799)。lookup が上の
			// goroutine に hoist されているので gate の射程外 — ここは
			// テストが唯一の回帰検知になる。
			if !repository.IsNotFound(replyFetchErr) {
				return nil, replyFetchErr
			}
			return nil, ErrReplyTargetNotFound
		}
		t := replyTarget
		// 退会したローカルの利用者のノートへの返信も、無いノートと同じに扱う (#4385)。
		if authorDeletedLocally(t) {
			return nil, ErrReplyTargetNotFound
		}
		// 可視性チェックを先に行う。FindByIDWithUserは無条件に行を返すため、
		// 不可視noteに対して別error (pure renote 等) を返すと「対象noteが
		// 何であるか」を攻撃者が推測できる情報漏洩になる。Devin review #270。
		if !CanSeeNote(in.User, t, s.followingRepo) {
			return nil, ErrCannotReplyToInvisibleNote
		}
		// pure renote (renoteIdあり、text/files/poll/cwなし) への返信は許可しない
		if IsPureRenote(t) {
			return nil, ErrCannotReplyToAPureRenote
		}
		// specified可視性noteへの返信時は visibility も specified でなければ拒否
		if t.Visibility == model.NoteVisibilitySpecified && visibility != model.NoteVisibilitySpecified {
			return nil, ErrCannotReplyToSpecifiedVisibility
		}
		// reply対象のユーザーに block されていたら拒否
		if t.UserID != in.User.ID {
			if err := s.checkBlocked(t.UserID, in.User.ID); err != nil {
				return nil, err
			}
		}
		// 返信対象の可視性に応じて段階クランプする (upstream 2026.7.0 #17747)。
		visibility = ClampVisibilityForReply(t.Visibility, visibility)
		// local-only な対象への reply は local-only にする (channel 外のみ、
		// upstream:541-543)。
		if t.LocalOnly && effectiveChannelID == nil {
			localOnly = true
		}
	}

	// pollのexpiresAtが既に過去なら弾く
	if in.Poll != nil && in.Poll.ExpiresAt != nil && in.Poll.ExpiresAt.Before(time.Now()) {
		return nil, ErrCannotCreateAlreadyExpiredPoll
	}

	// user 指定 channel の存在チェック (空文字正規化済 specifiedChannelID) と、
	// reply 継承で得た channel のアーカイブのチェック。channelHook 未設定なら
	// channel 機能無効として扱いエラーは返さない。
	//
	// reply 継承の channel も検証する。元 note が属する channel なので実在はするが、
	// アーカイブ済みかもしれない。アーカイブ済みの channel には、どの経路からも
	// 新しいノートを入れないため。指定した channel と同じなら 1 回で済ませる。
	// 注: reply 先 channel が削除済の極端ケースでは upstream (findOneBy→null で
	// channel=null) と異なり NO_SUCH_CHANNEL になる。mk-go に channel 削除経路が
	// 無く到達しない。
	if s.channelHook != nil {
		toCheck := make([]string, 0, 2)
		if specifiedChannelID != nil {
			toCheck = append(toCheck, *specifiedChannelID)
		}
		if effectiveChannelID != nil && (specifiedChannelID == nil || *effectiveChannelID != *specifiedChannelID) {
			toCheck = append(toCheck, *effectiveChannelID)
		}
		for _, chID := range toCheck {
			if err := s.channelHook.EnsureChannelExists(chID); err != nil {
				// **DB 障害を not-found に丸めない** (#2792)。丸めると障害が
				// NO_SUCH_CHANNEL (400) に化け、監視でも 5xx が立たない。
				if errors.Is(err, ErrChannelNotFound) {
					return nil, ErrChannelNotFound
				}
				return nil, fmt.Errorf("ensure channel exists: %w", err)
			}
		}
	}

	// プロhibited wordsチェック (meta.prohibitedWordsマッチ)。#2106 N12: poll choices も検査。
	var pollChoices []string
	if in.Poll != nil {
		pollChoices = in.Poll.Choices
	}
	if err := checkProhibitedWords(meta, keywordFields, pollChoices); err != nil {
		return nil, err
	}

	// 宛先は、存在する利用者だけに絞る (本家 NoteCreateService.fetchAndCreate の
	// visibleUsers)。絞らないと、実在しない id が宛先として残り、列の長さ (32) を超える
	// id では INSERT が落ちて 500 になる。上限の数にも、本家と同じく在る分だけを入れる。
	if visibility == model.NoteVisibilitySpecified && len(in.VisibleUserIDs) > 0 && s.userRepo != nil {
		existing, err := s.userRepo.FilterExistingIDsOnPrimary(in.VisibleUserIDs)
		if err != nil {
			return nil, fmt.Errorf("note: look up visible users: %w", err)
		}
		in.VisibleUserIDs = existing
	}

	parser, err := s.noteParser(in.Text, in.CW, pollChoices)
	if err != nil {
		return nil, err
	}

	// mention の解決はここで 1 回だけ行い、上限チェックと note.Mentions の
	// 両方で使い回す (host ごとの batch query を二重に投げないため)。
	// 本家 (NoteCreateService.create) は本文・CW・投票の選択肢を合わせた構文木から
	// メンションを取る。noExtractMentions のときは apMentions に [] が渡り、
	// 本文のメンションは上限の数にも入らない。
	//
	// DB に無いリモートの利用者は WebFinger で取りに行く (下の fetchRemoteMentions)。
	// ここでは DB の分だけで上限を判定する。取りに行っても数は増えるだけなので、
	// ここで超えていれば外向きのリクエストを出さずに弾ける。
	var mentionRes *mentionResolution
	if !in.NoExtractMentions && s.userRepo != nil {
		if mentions := extractNoteMentions(parser, in.Text, in.CW, in.Poll); len(mentions) > 0 {
			mentionRes = s.lookupMentionsInDB(mentions, in.User.Host)
		}
	}
	mentionUserIDs := mentionRes.userIDs()

	// mentionLimitチェック (role policiesの制限)
	if err := s.checkMentionLimit(in, visibility, replyTarget, mentionUserIDs); err != nil {
		return nil, err
	}

	// DB に無いリモートの利用者へのメンションを WebFinger + actor の取得で解決する
	// (本家 RemoteUserResolveService.resolveUser)。外向きのリクエストを出すので、
	// 返信先・引用先・ファイル・チャンネルの検証を全部通った後に行う (本家も
	// notes/create のエンドポイントで検証してから NoteCreateService.create に入る)。
	//
	// **取りに行く件数は上限の残りまでにする。** 取りに行く acct を全部「解決できる」
	// と見なして数え、上限を超えるなら取らずに弾く。本家は全件を取りに行ってから
	// 数えるので、結果が変わるのは「上限の残りを超える数の未知の acct を並べ、
	// そのうち十分な数が解決できなかった」ときだけ (本家は通し、mk-go は弾く)。
	// 解決できる acct だけなら本家も同じく弾く。これが無いと、応答しないホストへの
	// メンションを数百並べるだけで、投稿のハンドラを分単位で止められる。
	// 取った後は件数が上の見積もり以下にしかならないので、判定し直しは要らない。
	//
	// 保存から 24 時間を過ぎた利用者の再同期 (本家 resolveUser) も同じ枠で行う。
	// こちらは既に上の数に入っているので、件数の見積もりは増やさない。
	if mentionRes.hasRemoteWork() && s.remoteUserResolver != nil {
		accts, _ := mentionRes.fetchableAccts()
		if n := mentionTargetCount(in, visibility, replyTarget, mentionUserIDs) + len(accts); n > s.mentionLimitFor(in.User.ID) {
			return nil, ErrContainsTooManyMentions
		}
		s.fetchRemoteMentions(mentionRes)
		mentionUserIDs = mentionRes.userIDs()
	}

	now := time.Now()
	noteID := s.idGen.Generate(now)

	// hashtag 抽出: text/cw/投票の選択肢から #tag を拾い note.tags 列に格納する。
	// hashtags/trend の動的集計や hashtag 検索が機能するためには
	// note.tags が常に正しく埋められている必要がある (#655)。
	var tags []string
	if !in.NoExtractHashtags {
		var hashtagParts []string
		if in.Text != nil {
			hashtagParts = append(hashtagParts, *in.Text)
		}
		if in.CW != nil {
			hashtagParts = append(hashtagParts, *in.CW)
		}
		// 本家は本文・CW・投票の選択肢を合わせた構文木からハッシュタグを取る
		// (NoteCreateService.create の combinedTokens)。選択肢を見ないと、
		// 選択肢にだけ書いたタグがハッシュタグの検索やトレンドに載らない (#3330)。
		if in.Poll != nil {
			hashtagParts = append(hashtagParts, in.Poll.Choices...)
		}
		// upstream NoteCreateService は note.tags を normalizeForSearch (NFKC +
		// lowercase) で正規化し、>128 char を drop、32 件 cap してから格納する。
		// search-by-tag が同 normalize を query に適用するため一致させる (#1948-18)。
		tags = hashtag.ExtractNoteTagsWith(parser, hashtagParts...)
	}

	note := &model.Note{
		ID:                 noteID,
		UserID:             in.User.ID,
		Text:               in.Text,
		CW:                 in.CW,
		Visibility:         visibility,
		LocalOnly:          localOnly,
		ReactionAcceptance: in.ReactionAcceptance,
		ReplyID:            in.ReplyID,
		RenoteID:           in.RenoteID,
		ChannelID:          effectiveChannelID,
		FileIDs:            in.FileIDs,
		UserHost:           in.User.Host,
		Tags:               model.StringArray(tags),
	}

	// reply/renote先の非正規化フィールドを埋める
	if replyTarget != nil {
		note.ReplyUserID = &replyTarget.UserID
		note.ReplyUserHost = replyTarget.UserHost
		// thread-muting が深い thread でも効くよう threadId を thread root に揃える
		// (upstream NoteCreateService.ts:623-627: threadId = data.reply.threadId ??
		// data.reply.id)。reply の threadId が NULL だと thread-muting / isMutedThread /
		// timeline filter が reply を root と紐付けられず深さ2以上で破綻する (#1928)。
		threadID := replyTarget.ID
		if replyTarget.ThreadID != nil && *replyTarget.ThreadID != "" {
			threadID = *replyTarget.ThreadID
		}
		note.ThreadID = &threadID
	}
	if renoteTarget != nil {
		note.RenoteUserID = &renoteTarget.UserID
		note.RenoteUserHost = renoteTarget.UserHost
		note.RenoteChannelID = renoteTarget.ChannelID
	}

	// visibleUserIds は visibility=specified のときだけ保存する
	// (upstream insertNote:667 `visibility === 'specified' ? ... : []`)。
	// channel note は public 強制済なので同様に空 (upstream:464、#1855)。
	// 他 visibility に stray な指定が残ると、可視判定や list timeline の
	// push-down が「宛先」として拾ってしまう。
	if in.VisibleUserIDs != nil && !isChannelNote && note.Visibility == model.NoteVisibilitySpecified {
		note.VisibleUserIDs = in.VisibleUserIDs
	}

	// #2106 N13: specified(direct) note では reply target を必ず visibleUserIds に含める
	// (upstream NoteCreateService.ts:603-605)。これを欠くと reply 相手が note を閲覧できず
	// (CanSeeNote)・reply 通知も飛ばず (notifyVisibleToTarget)・AP の to にも入らないため
	// 連合先 reply 相手にも配送されない。client が visibleUserIds に reply 相手を含めずに
	// specified reply を送るケース (upstream contract は backend 補完を前提) を救う。
	// なお mention 対象は upstream も visibleUsers には追加しない (597-601 は visibleUsers
	// → mentionedUsers の向きで逆ではない) ため、ここでも追加しない。
	if note.Visibility == model.NoteVisibilitySpecified && replyTarget != nil && replyTarget.UserID != note.UserID {
		alreadyVisible := false
		for _, id := range note.VisibleUserIDs {
			if id == replyTarget.UserID {
				alreadyVisible = true
				break
			}
		}
		if !alreadyVisible {
			note.VisibleUserIDs = append(note.VisibleUserIDs, replyTarget.UserID)
		}
	}

	// メンションの抽出。ユーザー名+ホストをユーザーIDに解決する (解決は上で
	// 済ませてある。規則は resolveMentionUserIDs)。DB に無いユーザーは単に
	// スキップする。
	// userRepo が未設定のときは後方互換のため username 文字列をそのまま格納する。
	if !in.NoExtractMentions {
		if s.userRepo != nil {
			if len(mentionUserIDs) > 0 {
				note.Mentions = mentionUserIDs
			}
		} else if in.Text != nil {
			note.Mentions = extractMentions(parser, *in.Text)
		}
	}

	// upstream NoteCreateService.ts:610-621 と同じく、reply 先の投稿者と
	// (specified のとき) visibleUserIds を mentions に含める。notes/mentions や
	// followers note の可視判定 (shouldHideNote の mentions 分岐) がこの列を
	// 見ているため、欠けると「返信された相手」が自分宛ての返信を辿れない。
	// userRepo 未設定時は note.Mentions が username 文字列なので触らない。
	if s.userRepo != nil {
		if replyTarget != nil && replyTarget.UserID != note.UserID {
			note.Mentions = appendUniqueID(note.Mentions, replyTarget.UserID)
		}
		if note.Visibility == model.NoteVisibilitySpecified {
			for _, id := range note.VisibleUserIDs {
				note.Mentions = appendUniqueID(note.Mentions, id)
			}
		}
	}

	// 本家 insertNote と同じく、mentions のうちリモートの利用者を
	// mentionedRemoteUsers 列に書く。連合で配る content のメンションの href は
	// この列の url / uri から作る (#3329)。WebFinger で取ってきた利用者も入るよう、
	// mentions が確定した後で書く。
	if s.userRepo != nil && len(note.Mentions) > 0 {
		if allMentionsLocal(note.Mentions, mentionRes.localUserIDs(), replyTarget) {
			// ローカル同士の返信やメンションで、ノートの作成ごとに利用者の
			// クエリを 1 回増やさない。結果は引いた場合と同じ `[]`
			note.MentionedRemoteUsers = "[]"
		} else {
			note.MentionedRemoteUsers = s.mentionedRemoteUsersJSON(note.Mentions)
		}
	}

	// Custom emoji 名抽出: 本文・CW・投票の選択肢を MFM parse して :code: トークンを
	// 集める (#629、#4625)。連合配信時に renderer.addEmojiTags が note.Emojis を walk
	// して AP Note.tag に Emoji エントリを足すので、ここで埋めないと連合先で
	// custom emoji が画像化されず文字列のまま表示される。
	if !in.NoExtractEmojis {
		if names := collectNoteEmojis(parser, in.Text, in.CW, pollChoices); len(names) > 0 {
			note.Emojis = names
		}
	}

	if in.BeforeInsert != nil {
		if err := in.BeforeInsert(noteID); err != nil {
			return nil, err
		}
	}

	// 投票はノートと同じトランザクションで書く (本家 insertNote と同じ)。別々に書くと、
	// 投票の INSERT が落ちたときに、投票の無いノートだけが残る。
	var createdPoll *model.Poll
	if in.Poll != nil && len(in.Poll.Choices) > 0 {
		note.HasPoll = true
		createdPoll = &model.Poll{
			NoteID:         noteID,
			Multiple:       in.Poll.Multiple,
			Choices:        in.Poll.Choices,
			Votes:          make([]int64, len(in.Poll.Choices)),
			NoteVisibility: visibility,
			UserID:         in.User.ID,
			UserHost:       in.User.Host,
			ChannelID:      effectiveChannelID,
			ExpiresAt:      in.Poll.ExpiresAt,
		}
	}
	createPoll := func(tx *gorm.DB) error {
		if createdPoll == nil {
			return nil
		}
		return s.pollRepo.CreateWithTx(createdPoll, tx)
	}

	federationHookAllowed := true
	if s.localFederationLocker != nil && in.User.IsLocal() {
		err := s.localFederationLocker.WithLockedUser(in.User.ID, func(tx *gorm.DB, lockedUser *model.User) error {
			if hasRemoteActionTarget && s.localFederationObserver != nil && !s.localFederationObserver.IsExternallyAvailable(lockedUser) {
				return ErrFederationDisabled
			}
			federationHookAllowed = lockedUser.FederationStatus != model.FederationStatusPending && lockedUser.FederationStatus != model.FederationStatusOff
			if lockedUser.FederationStatus == model.FederationStatusOff {
				note.LocalOnly = true
			}
			if err := s.noteRepo.CreateWithTx(note, tx); err != nil {
				return err
			}
			return createPoll(tx)
		})
		if err != nil {
			return nil, err
		}
	} else if createdPoll != nil {
		if err := s.noteRepo.CreateThen(note, createPoll); err != nil {
			return nil, err
		}
	} else if err := s.noteRepo.Create(note); err != nil {
		return nil, err
	}

	// reply/renote先のカウンタを更新する。
	if replyTarget != nil {
		_ = s.noteRepo.IncrementCount(replyTarget.ID, "repliesCount", 1)
	}
	// upstream NoteCreateService の incRenoteCount 呼び出し条件と同一
	// (`data.renote && data.renote.userId !== user.id && !user.isBot`)。
	// quote renote も加算対象に含まれる — upstream に pure renote 限定の
	// 条件は無い (#2283)。自己 renote と bot の renote は加算しない。
	//
	// featured ランキング更新も upstream では incRenoteCount の中にあるので
	// 同じ条件で発火させる (#1687)。
	if renoteTarget != nil && renoteTarget.UserID != in.User.ID && !in.User.IsBot {
		_ = s.noteRepo.IncrementCount(renoteTarget.ID, "renoteCount", 1)
		s.updateFeaturedOnRenote(renoteTarget)
	}

	finalNote := s.hydrateCreated(note, in.User, createdPoll)

	// ベストエフォートフックを非同期で並列実行する。各フックは独立しており、
	// 失敗してもノート作成自体は成功扱い。TS版と同様にfire-and-forgetで配信する。
	if s.fanoutHook != nil {
		safeGoKind(s.background, s.hookSlots, hookFanout, func() { s.fanoutHook.OnNoteCreated(finalNote, in.User) })
	}
	if s.notificationHook != nil {
		safeGo(s.background, s.hookSlots, func() { s.notificationHook.OnNoteCreated(finalNote, in.User, replyTarget, renoteTarget) })
	}
	if s.federationHook != nil && federationHookAllowed {
		safeGo(s.background, s.hookSlots, func() { s.federationHook.OnNoteCreated(finalNote, in.User) })
	}
	// OnNotePosted は note が実際に属する effective channel (re-scope 後、#1859) で
	// 発火する。reply で別 channel に入った/外れた場合も正しい channel に通知する。
	if s.channelHook != nil && effectiveChannelID != nil {
		chID := *effectiveChannelID
		noteID := finalNote.ID
		authorID := in.User.ID
		safeGo(s.background, s.hookSlots, func() { s.channelHook.OnNotePosted(chID, noteID, authorID) })
	}
	if s.antennaHook != nil {
		// アンテナへの fan-out は同期で行う。upstream は
		// `antennaService.addNoteToAntennas(...)` を await しないが、Node の
		// シングルスレッドでは同一ティック内で Redis pipeline の発行まで
		// 進むため、投稿直後に antennas/notes を読んでも取りこぼさない。
		// goroutine に逃がすと Go ではその保証が無く、アンテナ数が多いほど
		// 遅れて実際に取りこぼす。判定は 1 note につき follow / list を
		// 1 回だけ引くようメモ化済み。
		s.antennaHook.OnNoteCreated(finalNote, in.User)
	}
	if s.indexHook != nil {
		safeGoKind(s.background, s.hookSlots, hookIndex, func() { s.indexHook.OnNoteCreated(finalNote) })
	}
	if s.chartHook != nil {
		safeGo(s.background, s.hookSlots, func() { s.chartHook.OnNoteCreated(finalNote) })
	}
	if s.hashtagHook != nil {
		// HashtagHook は実装側 (core/hashtag.Service) が内部で goroutine を
		// 起こす fire-and-forget 設計 (#719)。caller での safeGo wrap は不要。
		s.hashtagHook.OnNoteCreated(finalNote, in.User)
	}
	if s.webhookHook != nil {
		safeGo(s.background, s.hookSlots, func() { s.webhookHook.OnNoteCreated(finalNote, in.User, replyTarget, renoteTarget) })
	}
	// reply / renote / mention 各イベントを対象local userのmainにemit。
	// Misskey本家NoteCreateServiceと同じfan-out方針 (TS lines 792 / 809 / 935)。
	s.publishNoteMainEvents(finalNote, in.User, replyTarget, renoteTarget)

	// notesCount の増加は user 行への直接 UPDATE。userRepo 経由で叩くこと
	// で CachedUserRepository wrapper の invalidate が走り、stale notesCount
	// が profile API に出続ける問題を防ぐ (Devin review #552 BUG-2)。
	// userRepo 未配線の旧経路は noteRepo の同等メソッドにフォールバック。
	safeGo(s.background, s.hookSlots, func() {
		if s.userRepo != nil {
			_ = s.userRepo.IncrementNotesCount(in.User.ID, 1, time.Now())
			return
		}
		_ = s.noteRepo.IncrementUserNotesCount(in.User.ID, 1)
	})

	return finalNote, nil
}

// hydrateCreated returns the just-inserted note with the relations the
// packers and hooks read (User / Poll, and Renote / Reply with their own
// relations).
//
// 返信でもリノートでもない投稿は、INSERT した手元の値をそのまま使う (#3611)。
// 以前は FindByIDWithRelations で note + poll + user を読み直していた。手元の値で
// 足りるのは次の理由による。
//   - DB が埋める列 (default のある列) は、GORM が INSERT の RETURNING で手元へ
//     書き戻す。note にトリガーは無い
//   - 作成から hook までの間に、この要求は note の行を書き換えない
//   - poll は作った値をそのまま付ける (投票数は 0 で、まだ誰も投票できない)
//
// 作者は、要求の認証で使った in.User (token のキャッシュから来うる) ではなく
// DB から 1 本で読み直す。読み直していた頃と同じく、名前やアイコンの変更を
// 直後の投稿にも反映するため。CachedUserRepository.FindManyByIDs はキャッシュを
// 読まずに委譲する。
//
// 返信・リノートでは、埋め込む相手の relation (2 段目まで) が要るので、従来
// どおり FindByIDWithRelations で読み直す。どの経路でも、失敗したときは手元の
// 値に in.User を付けて返す (従来と同じ)。
func (s *CreateService) hydrateCreated(note *model.Note, author *model.User, poll *model.Poll) *model.Note {
	if note.ReplyID != nil || note.RenoteID != nil {
		if loaded, err := s.noteRepo.FindByIDWithRelations(note.ID); err == nil && loaded != nil {
			return loaded
		}
		note.User = author
		return note
	}
	note.User = author
	if s.userRepo != nil {
		if users, err := s.userRepo.FindManyByIDs([]string{author.ID}); err == nil && len(users) == 1 && users[0] != nil {
			note.User = users[0]
		}
	}
	note.Poll = poll
	return note
}

// updateFeaturedOnRenote boosts the renoted target note's featured engagement
// ranking (#1687, upstream NoteCreateService.incRenoteCount 内、score=5)。30%
// sampling、target が 3日以内、の gate を通った場合のみ。channel note は
// in-channel ranking、それ以外は public かつ local かつ非 reply のときに
// global + per-user ranking を更新する。caller 側で self-renote / bot を除外済。
func (s *CreateService) updateFeaturedOnRenote(target *model.Note) {
	if s.featuredRanking == nil || s.randFn == nil {
		return
	}
	if s.randFn() >= featuredSampleRate {
		return
	}
	created, err := s.idGen.ParseTime(target.ID)
	if err != nil || time.Since(created) >= featuredMaxNoteAge {
		return
	}
	ctx := context.Background()
	if target.ChannelID != nil && *target.ChannelID != "" {
		if target.ReplyID == nil {
			_ = s.featuredRanking.UpdateInChannelNotesRanking(ctx, *target.ChannelID, target.ID, 5)
		}
		return
	}
	if target.Visibility == model.NoteVisibilityPublic && target.UserHost == nil && target.ReplyID == nil {
		_ = s.featuredRanking.UpdateGlobalNotesRanking(ctx, target.ID, 5)
		_ = s.featuredRanking.UpdatePerUserNotesRanking(ctx, target.UserID, target.ID, 5)
	}
}

// publishNoteMainEvents fans out `reply`, `renote`, and `mention` events to
// the relevant local users' main channels. TS本家と同じくdedupはせず、
// 同一userに対して複数イベント(例: 相手へのリプライかつメンション)が
// 並列で届きうる(frontendはイベント種別ごとに意味付けるため)。
//
// 旧実装は target が note を見られるか検証せずに `(*entity.Packer).PackNote` の full
// payload (Text / CW / Files / Renote / Reply embed) を main stream に流して
// いた (#1472)。followers visibility note を非フォロワー reply/renote/mention
// target に届けたり、specified visibility note を visibleUserIDs 外の
// mentioned user に届けて本文が漏れる IDOR が成立していた。各 publish の前に
// CanSeeNote 同等の判定で gate する: REST `i/notifications` (#1444) / stream
// `notifications:` (#1471) と doctrine を揃える。
func (s *CreateService) publishNoteMainEvents(note *model.Note, author *model.User, replyTarget, renoteTarget *model.Note) {
	if s.mainStreamPublisher == nil {
		return
	}
	packed := s.entityPacker.PackNote(note, s.idGen)
	// reply: reply先がlocal (UserHost == nil) かつ自分自身へのリプライで
	// ない場合にemit。visibility gate (#1472): reply target が note を見ら
	// れないとき (= 非 follower や visibleUserIds 外) は本文 leak になるので
	// publish skip。CanSeeNote は viewer.ID == note.UserID で短絡するため
	// 著者自身への self-reply は元から exclude されている `UserID != author.ID`
	// と重ねて防御。
	if replyTarget != nil && replyTarget.UserHost == nil && replyTarget.UserID != author.ID {
		viewer := &model.User{ID: replyTarget.UserID}
		// upstream はスレッドミュート中の reply 先には reply event を出さない
		// (#1954)。thread は reply 先ノートの threadId (無ければ自身の id)。
		if canSeeNoteForStream(viewer, note, s.followingRepo) && !s.isThreadMuted(replyTarget.UserID, replyTarget) {
			s.mainStreamPublisher.PublishMainEvent(replyTarget.UserID, "reply", packed)
		}
	}
	// renote: 同上 (TS: caller ≠ target author条件あり)。visibility gate も
	// reply と同じ理由で必要。renote target が non-follower の場合、quote
	// renote (= Text/CW 持ち) は本文ごと leak する。
	if renoteTarget != nil && renoteTarget.UserHost == nil && renoteTarget.UserID != author.ID {
		viewer := &model.User{ID: renoteTarget.UserID}
		if canSeeNoteForStream(viewer, note, s.followingRepo) {
			s.mainStreamPublisher.PublishMainEvent(renoteTarget.UserID, "renote", packed)
		}
	}
	// mention: note.Mentionsは(userRepo設定時)user ID配列なので、
	// 各userをfetchしてlocalかつauthor自身でなければemitする。
	// userRepo未設定時はMentionsがusername文字列のため解決不能でスキップ。
	if s.userRepo == nil {
		return
	}
	for _, uid := range note.Mentions {
		if uid == author.ID {
			continue
		}
		u, err := s.userRepo.FindByID(uid)
		if err != nil || u == nil {
			continue
		}
		if u.Host != nil {
			continue // remote user — AP配送(別レイヤ)が担当
		}
		// visibility gate (#1472): specified visibility 経路では note.Mentions
		// と note.VisibleUserIDs が乖離しうる (本文に @x が含まれるが visible
		// 指定は別) ため、CanSeeNote の slices.Contains で visibleUserIDs 外の
		// mention target を弾く。followers visibility 経路でも non-follower
		// mention をここで止める。
		if !canSeeNoteForStream(u, note, s.followingRepo) {
			continue
		}
		// mention 先がこのスレッドをミュートしていれば mention event を出さない
		// (#1954)。thread は新規ノート自身の threadId (無ければ自身の id)。
		if s.isThreadMuted(uid, note) {
			continue
		}
		s.mainStreamPublisher.PublishMainEvent(uid, "mention", packed)
	}
}

// isThreadMuted reports whether userID has muted the thread that threadNote
// belongs to. The thread root is threadNote.ThreadID (falling back to its own
// id), mirroring upstream `note.threadId ?? note.id`. Returns false when the
// repository is not wired (gate disabled) or on lookup error (fail-open: emit).
func (s *CreateService) isThreadMuted(userID string, threadNote *model.Note) bool {
	if s.threadMuteRepo == nil || threadNote == nil {
		return false
	}
	threadID := threadNote.ID
	if threadNote.ThreadID != nil && *threadNote.ThreadID != "" {
		threadID = *threadNote.ThreadID
	}
	muted, err := s.threadMuteRepo.Exists(userID, threadID)
	return err == nil && muted
}

// Mention represents a single user mention extracted from note text.
type Mention struct {
	Username string
	Host     string // ホスト指定がない場合は空文字
}

// appendUniqueID appends id to ids unless it is already present.
func appendUniqueID(ids []string, id string) []string {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	return append(ids, id)
}

// ExtractMentions extracts mention usernames from a note text.
// 戻り値はusername (ホストなしの場合) または "username@host" (リモートユーザー指定の場合)。
// Misskeyのnote.mentions列はユーザーIDの配列だが、本サービスではユーザー解決を
// 別レイヤで行う前提で、ここではユーザー名形式のままで返す。重複は除去する。
func ExtractMentions(text string) []string {
	return extractMentions(mfm.Parser{}, text)
}

func extractMentions(p mfm.Parser, text string) []string {
	mentions := extractMentionStructs(p, text)
	if len(mentions) == 0 {
		return nil
	}
	out := make([]string, 0, len(mentions))
	for _, m := range mentions {
		key := m.Username
		if m.Host != "" {
			key = m.Username + "@" + m.Host
		}
		out = append(out, key)
	}
	return out
}

// ExtractMentionStructs returns the mentions in text as structured Mention
// values, ordered by first appearance and dedup'd by exact username and host.
// Mirrors upstream extractMentions(mfm.parse(text)): only mention nodes of the
// MFM tree count, so an "@" inside code, a link label, a URL or an e-mail
// address is not a mention.
//
// 本家は正規表現ではなく、MFMのパーサが作ったmentionノードだけを使う
// (misc/extract-mentions.ts)。正規表現で拾うと、メールアドレスやコードの中の
// @がメンションになり、末尾の"."をhostに含めて宛先を落とす(#3304)。
func ExtractMentionStructs(text string) []Mention {
	return extractMentionStructs(mfm.Parser{}, text)
}

func extractMentionStructs(p mfm.Parser, text string) []Mention {
	if text == "" {
		return nil
	}
	seen := make(map[Mention]struct{})
	var out []Mention
	var walk func(n *mfm.Node)
	walk = func(n *mfm.Node) {
		if n.Type == mfm.NodeMention {
			username, _ := n.Props["username"].(string)
			host, _ := n.Props["host"].(string)
			m := Mention{Username: username, Host: host}
			if _, dup := seen[m]; !dup {
				seen[m] = struct{}{}
				out = append(out, m)
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range p.Parse(text) {
		walk(n)
	}
	return out
}

// IsPureRenote reports whether the persisted note is a pure renote (no text,
// no cw, no poll, no files, no reply target). 連合先で Create と Announce を切り替える際に使う。
func IsPureRenote(n *model.Note) bool {
	// Create に引用の印を付ける条件 (activitypub.IsQuote) と食い違うと、引用が
	// ただの投稿として連合に出るので、判定を1つにする。renote + reply は本家の
	// isQuote と同じく引用に数える (#1882)。
	return n != nil && n.RenoteID != nil && !activitypub.IsQuote(n)
}

// sameChannel reports whether two optional channel IDs refer to the same channel.
// Both nil or same pointer or same string → true; differing strings → false.
func sameChannel(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// normalizeChannelID は channelId pointer を正規化する: nil / 空文字 (不正入力) は
// 「非 channel」を表す nil に畳む (#1859)。これで silencing / force / 構築など全 gate
// で空文字 channelId を一貫して非 channel 扱いできる (upstream は misskey:id schema で
// 空文字を 400 reject する)。
func normalizeChannelID(id *string) *string {
	if id == nil || *id == "" {
		return nil
	}
	return id
}

// matchesSensitiveWords reports whether the note's CW or text contains any
// word listed in meta.sensitiveWords. Used by Create to demote public note
// visibility to home.
//
// **mk-go independent hardening (Ed25519 / TOTP replay / bcrypt 72-byte と
// 同系列の judgment call、upstream には存在しない strict 化)**:
//
// upstream Misskey TS NoteCreateService.ts:469 は `cw ?? text ?? ”` で 1
// field だけを check する JS nullish coalescing 仕様で、admin が CW を
// 設定するだけで text 側の sensitive 検出を bypass できる known な穴が
// ある。mk-go では PR #1105 (drop-in fix) で upstream parity を維持し、
// PR #1106 で **CW と text を独立に check** して bypass を塞いだ。
//
// 各 field を独立に IsKeyWordIncluded に渡すことで、regex フィルタの
// `^/$` boundary も field 単位で正しく解釈される (concat 案だと改行
// 越境 match が発生して挙動が予測しにくくなる)。
//
// meta は呼び元の Create が 1 度だけ fetch して渡す (perf: 連続 Fetch を
// 統合)。meta が nil または sensitiveWords が空 → false (no match)。
// caller が fetch error で nil を渡すケースも fail-open で false: 反映漏れ
// の方が「投稿が思わぬ form で blocked される」より影響軽微で、upstream
// も同タイミングで throw しないので挙動も揃う。
//
// 本家と同じく、欄の中の URL を表示される形に直したもの (apmfm.KeywordCheckTarget)
// も同じ欄の一部として判定する。
func matchesSensitiveWords(meta *model.Meta, fields *apmfm.KeywordFields) bool {
	if meta == nil || len(meta.SensitiveWords) == 0 {
		return false
	}
	words := []string(meta.SensitiveWords)
	return keyword.IsKeyWordIncluded(fields.CW(), words) || keyword.IsKeyWordIncluded(fields.Text(), words)
}

// checkProhibitedWords scans cw + text + poll choices for any word listed in
// meta.prohibitedWords. Returns ErrContainsProhibitedWords on match.
// meta が nil または prohibitedWords が空なら skip する (= caller の
// fetch error も nil 渡しで fail-open される)。meta は呼び元の Create が
// 1 度だけ fetch して渡す (perf: matchesSensitiveWords と統合)。
//
// #2106 N12: 旧実装は text+cw のみを strings.ToLower→Contains で素朴に検査し、
// poll choices を見ず、`/regex/flags` / スペース区切り AND も解釈せず、強制 lowercase で
// case-sensitive な upstream とも乖離していた。matchesSensitiveWords と同じく
// keyword.IsKeyWordIncluded (regex / space-AND / case-sensitive) に揃え、upstream
// checkProhibitedWordsContain と同じく poll choices も検査対象に含める。各 field を
// 独立に渡すのは sensitiveWords (#1106) と同方針 (concat 案は改行越境 match で挙動が読みにくい)。
// cw と text は、欄の中の URL を表示される形に直したもの (apmfm.KeywordCheckTarget) も
// 同じ欄の一部として判定する (本家 checkProhibitedWordsContain と同じく URL も見る)。
func checkProhibitedWords(meta *model.Meta, fields *apmfm.KeywordFields, pollChoices []string) error {
	if meta == nil || len(meta.ProhibitedWords) == 0 {
		return nil
	}
	words := []string(meta.ProhibitedWords)
	if keyword.IsKeyWordIncluded(fields.CW(), words) || keyword.IsKeyWordIncluded(fields.Text(), words) {
		return ErrContainsProhibitedWords
	}
	for _, choice := range pollChoices {
		if choice != "" && keyword.IsKeyWordIncluded(choice, words) {
			return ErrContainsProhibitedWords
		}
	}
	return nil
}

// Mention resolution mirrors upstream NoteCreateService.extractMentionedUsers:
// a mention without a host belongs to the author's host (`m.host ??
// user.host`), a mention of this instance's own host is a local user, an
// unknown remote user is resolved via WebFinger (RemoteUserResolveService.
// resolveUser), and the resolved users are dedup'd by ID. lookupMentionsInDB
// does the DB part and fetchRemoteMentions the WebFinger part.

// mentionResolution holds the per-mention result of mention resolution.
type mentionResolution struct {
	mentions []Mention
	// hosts[i] is the lookup host of mentions[i] ("" = local).
	hosts []string
	// ids[i] is the resolved user ID of mentions[i] ("" = unresolved).
	ids []string
	// fetchable lists the indices of remote mentions the DB lookup answered
	// with "no such user", i.e. the ones to resolve via WebFinger.
	fetchable []int
	// stale maps the indices of remote mentions the DB answered with a user
	// whose data is due for a re-sync to that user.
	stale map[int]*model.User
}

// userIDs returns the resolved user IDs in mention order, dedup'd by ID.
func (r *mentionResolution) userIDs() []string {
	if r == nil {
		return nil
	}
	out := make([]string, 0, len(r.ids))
	for _, id := range r.ids {
		// 本家は解決した利用者を ID で重複除去する。大文字小文字だけ違う
		// `@Alice @alice` は別の mention ノードだが同じ利用者になる。
		out = appendUniqueID(out, id)
	}
	return out
}

// localUserIDs returns the IDs of the mentions resolved as local users.
func (r *mentionResolution) localUserIDs() map[string]bool {
	if r == nil {
		return nil
	}
	local := make(map[string]bool)
	for i, id := range r.ids {
		if id != "" && r.hosts[i] == "" {
			local[id] = true
		}
	}
	return local
}

// allMentionsLocal reports whether every ID in mentions is already known to be
// a local user: a mention resolved under this host, or the author of the
// replied note when that note is local. Recipients of a specified note are
// not known here, so they make it false.
func allMentionsLocal(mentions []string, localMentionIDs map[string]bool, replyTarget *model.Note) bool {
	for _, id := range mentions {
		if localMentionIDs[id] {
			continue
		}
		if replyTarget != nil && replyTarget.UserID == id && replyTarget.UserHost == nil {
			continue
		}
		return false
	}
	return true
}

// mentionedRemoteUsersJSON returns the `mentionedRemoteUsers` column for the
// note's mentions: the remote users among them, in the same order, as upstream
// NoteCreateService.insertNote writes it (uri, url from the user's profile,
// username, host).
//
// 本家は利用者を引けないとノートの作成ごと失敗する。mk-go は作成を止めず、
// 引けなかった分は列に入れない (メンションの href が自サーバーの /@acct になる
// だけで、宛先や通知は mentions 列で決まる)。プロフィールを引けないときは url を
// 省き、本家と同じく uri へのリンクにする。
func (s *CreateService) mentionedRemoteUsersJSON(mentions []string) string {
	users, err := s.userRepo.FindManyByIDs(mentions)
	if err != nil {
		slog.Warn("note: looking up mentioned users failed; mentionedRemoteUsers left empty", "err", err)
		return "[]"
	}
	byID := make(map[string]*model.User, len(users))
	var remoteIDs []string
	for _, u := range users {
		if u.Host != nil {
			byID[u.ID] = u
			remoteIDs = append(remoteIDs, u.ID)
		}
	}
	urlByID := make(map[string]*string, len(remoteIDs))
	if len(remoteIDs) > 0 {
		profiles, err := s.userRepo.FindProfilesByUserIDs(remoteIDs)
		if err != nil {
			slog.Warn("note: looking up mentioned users' profiles failed; urls omitted", "err", err)
		}
		for _, p := range profiles {
			urlByID[p.UserID] = p.URL
		}
	}
	out := make([]apmfm.MentionedRemoteUser, 0, len(remoteIDs))
	for _, id := range mentions {
		u, ok := byID[id]
		if !ok {
			continue
		}
		// 同じ利用者は mentions に 1 度しか入らないが、念のため 2 度目は書かない
		delete(byID, id)
		var uri string
		if u.URI != nil {
			uri = *u.URI
		}
		out = append(out, apmfm.MentionedRemoteUser{URI: uri, URL: urlByID[id], Username: u.Username, Host: u.Host})
	}
	// JSON.stringify と同じく `<` `>` `&` をエスケープしない (url の query に
	// `&` が入る)。要素は文字列とそのポインタだけなので、Encode は失敗しない
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return strings.TrimSuffix(b.String(), "\n")
}

// lookupMentionsInDB resolves mentions against the user table only.
//
// host ごとに 1 query にまとめる (#300 1-5)。元実装は mention 数 N に対して
// N 回 FindByUsernameLower を直列に叩いていたが、host 単位で IN(?) にして
// ラウンドトリップを host 種類数まで削減する。
func (s *CreateService) lookupMentionsInDB(mentions []Mention, authorHost *string) *mentionResolution {
	if s.userRepo == nil || len(mentions) == 0 {
		return nil
	}
	r := &mentionResolution{
		mentions: mentions,
		hosts:    make([]string, len(mentions)),
		ids:      make([]string, len(mentions)),
	}
	byHost := make(map[string][]string)
	for i, m := range mentions {
		h := s.mentionLookupHost(m.Host, authorHost)
		r.hosts[i] = h
		byHost[h] = append(byHost[h], m.Username)
	}
	// resolved[host][usernameLower] = user
	resolved := make(map[string]map[string]*model.User, len(byHost))
	for host, names := range byHost {
		var hostPtr *string
		if host != "" {
			h := host
			hostPtr = &h
		}
		users, err := s.userRepo.FindManyByUsernamesAndHost(names, hostPtr)
		if err != nil {
			// 1 host の lookup 失敗は当該 host の mention を諦めて後続を
			// 続行する (元実装も err 時 skip だった)。WebFinger にも回さない。
			// DB の障害を外向きのリクエストに化けさせないため (#2792 と同じ理由)。
			continue
		}
		m := make(map[string]*model.User, len(users))
		for _, u := range users {
			m[u.UsernameLower] = u
		}
		resolved[host] = m
	}
	resyncer, _ := s.remoteUserResolver.(RemoteUserResyncer)
	for i, mn := range mentions {
		hostMap, ok := resolved[r.hosts[i]]
		if !ok {
			continue
		}
		if u, ok := hostMap[strings.ToLower(mn.Username)]; ok {
			r.ids[i] = u.ID
			// 本家 resolveUser は DB にあった利用者も、保存から 24 時間を過ぎて
			// いれば WebFinger から取り直す (下の fetchRemoteMentions で行う)。
			if r.hosts[i] != "" && resyncer != nil && resyncer.NeedsResync(u) {
				if r.stale == nil {
					r.stale = make(map[int]*model.User)
				}
				r.stale[i] = u
			}
			continue
		}
		// ローカルの利用者は取りに行く先が無い (本家も findOneBy の結果だけ)。
		if r.hosts[i] != "" {
			r.fetchable = append(r.fetchable, i)
		}
	}
	return r
}

// remoteMentionFetchConcurrency bounds the WebFinger + actor fetches run in
// parallel for one note.
//
// 本家は Promise.all で全件を同時に投げる。mk-go は goroutine を無制限に
// 立てないよう並列数だけ絞る (結果の集合と順序は変わらない)。
const remoteMentionFetchConcurrency = 4

// defaultRemoteMentionFetchTimeout is the overall deadline of the remote
// mention fetches of one note.
//
// 本家には全体の締め切りが無い。mk-go は投稿のハンドラ (と予約投稿の job。
// lock の TTL は 5 分) を外部のサーバーの応答待ちで止めないよう、全体を 20 秒で
// 打ち切る。1 件の WebFinger の client timeout (10 秒) を 2 巡できる長さ。
// 締め切りに間に合わなかった分は、取得に失敗したものとして扱う (本家の
// `.catch(() => null)` と同じ結末)。
const defaultRemoteMentionFetchTimeout = 20 * time.Second

// remoteMentionFetchTimeout returns the overall fetch deadline (overridable in
// tests).
func (s *CreateService) remoteMentionFetchTimeout() time.Duration {
	if s.remoteMentionTimeout > 0 {
		return s.remoteMentionTimeout
	}
	return defaultRemoteMentionFetchTimeout
}

// remoteMentionAcct is one `username@host` to resolve via WebFinger.
type remoteMentionAcct struct{ usernameLower, host string }

// fetchableAccts groups r.fetchable by acct (case-insensitive username), in
// mention order.
func (r *mentionResolution) fetchableAccts() ([]remoteMentionAcct, map[remoteMentionAcct][]int) {
	byAcct := make(map[remoteMentionAcct][]int)
	var order []remoteMentionAcct
	if r == nil {
		return nil, byAcct
	}
	for _, i := range r.fetchable {
		a := remoteMentionAcct{strings.ToLower(r.mentions[i].Username), r.hosts[i]}
		if _, ok := byAcct[a]; !ok {
			order = append(order, a)
		}
		byAcct[a] = append(byAcct[a], i)
	}
	return order, byAcct
}

// isUnreachableHostError reports whether err from a remote resolve means the
// host itself could not be reached (DNS / connect / TLS failure or timeout),
// as opposed to "this account does not exist".
func isUnreachableHostError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// staleAccts groups r.stale by acct, in mention order, with the stored user of
// each acct.
func (r *mentionResolution) staleAccts() ([]remoteMentionAcct, map[remoteMentionAcct][]int, map[remoteMentionAcct]*model.User) {
	byAcct := make(map[remoteMentionAcct][]int)
	users := make(map[remoteMentionAcct]*model.User)
	var order []remoteMentionAcct
	if r == nil {
		return nil, byAcct, users
	}
	for i := range r.mentions {
		u, ok := r.stale[i]
		if !ok {
			continue
		}
		a := remoteMentionAcct{strings.ToLower(r.mentions[i].Username), r.hosts[i]}
		if _, ok := byAcct[a]; !ok {
			order = append(order, a)
			users[a] = u
		}
		byAcct[a] = append(byAcct[a], i)
	}
	return order, byAcct, users
}

// hasRemoteWork reports whether fetchRemoteMentions has anything to do.
func (r *mentionResolution) hasRemoteWork() bool {
	return r != nil && (len(r.fetchable) > 0 || len(r.stale) > 0)
}

// remoteMentionJob is one acct for fetchRemoteMentions: an unknown acct to
// resolve (stored == nil) or a stored user to re-sync.
type remoteMentionJob struct {
	acct    remoteMentionAcct
	stored  *model.User
	indices []int
}

// fetchRemoteMentions resolves the fetchable mentions of r through the
// RemoteUserResolver and re-syncs the stale ones, filling r.ids in place. A
// failed fetch leaves the mention unresolved, like upstream's
// `resolveUser(...).catch(() => null)`; so does a failed re-sync, since
// upstream's resolveUser throws for it too.
//
// The fetches run at most remoteMentionFetchConcurrency at a time, share one
// overall deadline, and skip the rest of a host once that host turned out to be
// unreachable. The caller caps the number of accts (see Create).
func (s *CreateService) fetchRemoteMentions(r *mentionResolution) {
	if !r.hasRemoteWork() || s.remoteUserResolver == nil {
		return
	}
	// 同じ利用者を大文字小文字違いで並べても、取りに行くのは 1 回にする。
	order, byAcct := r.fetchableAccts()
	staleOrder, staleByAcct, staleUsers := r.staleAccts()
	r.fetchable = nil
	r.stale = nil
	jobs := make([]remoteMentionJob, 0, len(order)+len(staleOrder))
	for _, a := range order {
		jobs = append(jobs, remoteMentionJob{acct: a, indices: byAcct[a]})
	}
	resyncer, _ := s.remoteUserResolver.(RemoteUserResyncer)
	if resyncer != nil {
		for _, a := range staleOrder {
			jobs = append(jobs, remoteMentionJob{acct: a, stored: staleUsers[a], indices: staleByAcct[a]})
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.remoteMentionFetchTimeout())
	defer cancel()

	type result struct {
		k      int
		id     string
		failed bool
	}
	// 締め切りの後に返ってきた goroutine が詰まらないよう、全件分の容量を取る。
	results := make(chan result, len(jobs))
	sem := make(chan struct{}, remoteMentionFetchConcurrency)
	var deadMu sync.Mutex
	deadHosts := make(map[string]struct{})
	isDead := func(host string) bool {
		deadMu.Lock()
		defer deadMu.Unlock()
		_, ok := deadHosts[host]
		return ok
	}

	pending := 0
launch:
	for k, job := range jobs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break launch
		}
		// 到達できなかったホストの残りは取りに行かない。応答しないホストへの
		// メンションを並べても、待つのは並列数ぶんの 1 巡だけになる。
		if isDead(job.acct.host) || ctx.Err() != nil {
			<-sem
			if ctx.Err() != nil {
				break launch
			}
			continue
		}
		pending++
		go func(k int, job remoteMentionJob) {
			res := result{k: k}
			// defer は逆順に走る: 結果を送る → sem を返す。到達不能の印は sem を
			// 返す前に付くので、次に起動される goroutine は必ずそれを見る。
			defer func() { <-sem }()
			defer func() { results <- res }()
			defer func() {
				// 外部の応答を扱う経路なので、panic で投稿ごと落とさない。
				if rec := recover(); rec != nil {
					slog.Error("note create: remote mention resolve panicked", "host", job.acct.host, "panic", rec)
				}
			}()
			var (
				u   *model.User
				err error
			)
			if job.stored != nil {
				u, err = resyncer.ResyncIfStale(job.stored)
			} else {
				u, err = s.remoteUserResolver.ResolveByUsernameHost(job.acct.usernameLower, job.acct.host)
			}
			if err != nil {
				res.failed = true
				if isUnreachableHostError(err) {
					deadMu.Lock()
					deadHosts[job.acct.host] = struct{}{}
					deadMu.Unlock()
				}
				return
			}
			if u != nil {
				res.id = u.ID
			} else {
				res.failed = true
			}
		}(k, job)
	}

	got := make([]result, len(jobs))
collect:
	for pending > 0 {
		select {
		case res := <-results:
			pending--
			got[res.k] = res
		case <-ctx.Done():
			// 取得中のものは待たない。resolver の HTTP client は自前の timeout で
			// 終わり、結果は上の容量付きの channel に捨てられる。
			slog.Info("note create: remote mention resolve deadline exceeded", "pending", pending)
			break collect
		}
	}
	for k, job := range jobs {
		res := got[k]
		switch {
		case res.id != "":
			for _, i := range job.indices {
				r.ids[i] = res.id
			}
		case job.stored != nil && res.failed:
			// 再同期に失敗した利用者へのメンションは本家と同じく落とす
			// (resolveUser が投げ、extractMentionedUsers の catch で null になる)。
			// 締め切りや到達不能のホストで試さなかった分は、失敗を確かめていない
			// ので DB の利用者のまま残す。
			for _, i := range job.indices {
				r.ids[i] = ""
			}
		}
	}
}

// mentionLookupHost returns the host to look a mention up under: "" for a
// local user (no host, or this instance's own host), otherwise the mention's
// host (or the author's host when the mention has none) normalized by
// idnhost.Puny, i.e. lower-cased and in punycode.
func (s *CreateService) mentionLookupHost(host string, authorHost *string) string {
	if host == "" && authorHost != nil {
		host = *authorHost
	}
	if host == "" {
		return ""
	}
	// 正規形 (小文字 + punycode) で返す。本家も resolveUser の先頭で toPuny を
	// 掛けてから引く。生の綴りのままだと `@a@Remote.example @a@remote.example` が
	// 別の acct として数えられ (上限で弾かれる)、同じ相手へ 2 回 WebFinger を投げ、
	// 到達不能の印も綴りごとに分かれる (#3330)。
	host = idnhost.Puny(host)
	if s.localHost != "" && host == s.localHost {
		return ""
	}
	return host
}

// extractNoteMentions returns the mentions of the note's text, CW and poll
// choices in this order, like upstream which parses the three and concatenates
// the trees before extractMentions.
func extractNoteMentions(p mfm.Parser, text, cw *string, poll *PollInput) []Mention {
	var out []Mention
	seen := make(map[Mention]struct{})
	add := func(src string) {
		for _, m := range extractMentionStructs(p, src) {
			if _, dup := seen[m]; dup {
				continue
			}
			seen[m] = struct{}{}
			out = append(out, m)
		}
	}
	if text != nil {
		add(*text)
	}
	if cw != nil {
		add(*cw)
	}
	if poll != nil {
		for _, c := range poll.Choices {
			add(c)
		}
	}
	return out
}

// checkMentionLimit counts the note's mention targets and compares them against
// the author's `mentionLimit` role policy (#2321).
//
// Mirrors upstream NoteCreateService.create: the count is the number of
// distinct users in `mentionedUsers`, which holds the resolved mentions, the
// author of the reply target (unless it is the author) and, for a specified
// note, the recipients. A mention that does not resolve to a user is not
// counted. The local API passes no apMentionRawCount, so the max with it is a
// no-op here (the AP path takes it in Resolver.IngestNote).
//
// 以前は解決できなかった mention も文字列のまま数えていたが (#3330)、本家は
// 数えない。解決できない mention は通知も配送も Mention tag も作らないので、
// 数えないことで弾けなくなる害は無い。
func (s *CreateService) checkMentionLimit(in CreateInput, visibility model.NoteVisibility, replyTarget *model.Note, mentionUserIDs []string) error {
	n := mentionTargetCount(in, visibility, replyTarget, mentionUserIDs)
	// upstream の条件は `mentionCount > 0 && mentionCount > mentionLimit` で、
	// limit 側にガードは無い。mk-go は `limit > 0` を条件にしていたため、
	// ロールで mentionLimit=0 (メンション全面禁止) を設定しても判定ごと
	// スキップされ、いくらでもメンションできてしまっていた。
	if n > 0 && n > s.mentionLimitFor(in.User.ID) {
		return ErrContainsTooManyMentions
	}
	return nil
}

// mentionTargetCount returns the number of distinct users in upstream's
// `mentionedUsers`: the resolved mentions, the reply target's author (unless it
// is the author) and, for a specified note, the recipients.
func mentionTargetCount(in CreateInput, visibility model.NoteVisibility, replyTarget *model.Note, mentionUserIDs []string) int {
	targets := make(map[string]struct{})
	for _, id := range mentionUserIDs {
		targets[id] = struct{}{}
	}
	// 本家は自分の投稿への返信では返信先の作者を足さない
	// (`user.id !== data.reply.userId`)。
	if replyTarget != nil && replyTarget.UserID != in.User.ID {
		targets[replyTarget.UserID] = struct{}{}
	}
	if visibility == model.NoteVisibilitySpecified {
		for _, id := range in.VisibleUserIDs {
			targets[id] = struct{}{}
		}
	}
	return len(targets)
}

// mentionLimitFor resolves the effective mentionLimit for userID, falling back
// to DefaultMentionLimit when the provider is unwired or the policy is absent /
// of an unexpected type. fail-soft にするのは、policy が引けないことを理由に
// 投稿そのものを止めるのは過剰なため (上限は既定値で効き続ける)。
func (s *CreateService) mentionLimitFor(userID string) int {
	return MentionLimitFor(s.rolePolicyProvider, userID)
}

// MentionLimitFor resolves userID's effective `mentionLimit` role policy from
// p, falling back to DefaultMentionLimit when p is nil or the policy is absent
// or of an unexpected type. It applies to remote users as well: upstream
// NoteCreateService.create reads `roleService.getUserPolicies(user.id)` for
// every author, so the base policies and the roles assigned to (or
// conditionally matching) a remote user govern its inbound notes too.
func MentionLimitFor(p role.PolicyProvider, userID string) int {
	if p == nil || userID == "" {
		return DefaultMentionLimit
	}
	policies := p.GetUserPolicies(userID)
	if policies == nil {
		return DefaultMentionLimit
	}
	// 戻り値が int なので小数は切り捨てる。**厳しい側に倒れる**ので
	// ゲートが消える方向ではない (0.5 → 0 = メンション不可、#2613)。
	if v, ok := role.PolicyNumber(policies["mentionLimit"]); ok {
		return int(math.Floor(v))
	}
	return DefaultMentionLimit
}

// DefaultMentionLimit mirrors role.DefaultPolicies().mentionLimit. corenote から
// 直接 role.DefaultPolicies() を import すると循環依存になるため、同期を保つ
// 意図で本家TSの現行既定値 (20) を const として直書きしている。
//
// ローカルの note 作成でも連合の inbound 経路 (Resolver.IngestNote) でも role
// policy の値が優先され (#2321 / #3330)、本定数は provider 未配線 / policy 不在時の
// フォールバックとして使う。
const DefaultMentionLimit = 20

// checkFileIDs verifies all provided fileIds exist and belong to the user.
// DriveFileRepo未設定ならskipする。
// TS本家は user.id 所有の files のみ拾うが、Go の DriveFileRepo は ID ベース
// の bulk 取得しか持たないため、取得後に userId 一致をチェックする。
// 本家TSは Promise.all で個別解決するため fileIds に重複があっても通る。
// Go 側も `WHERE id IN ?` の SQL 重複排除による false positive を避けるため、
// 返却 file を「所有者一致の ID 集合」に畳んだ上で、入力 ID が全て集合に
// 含まれることを確認する (Devin review #270)。
func (s *CreateService) checkFileIDs(userID string, fileIDs []string) error {
	if len(fileIDs) == 0 || s.driveFileRepo == nil {
		return nil
	}
	files, err := s.driveFileRepo.ListByFileIDs(fileIDs)
	if err != nil {
		return err
	}
	owned := make(map[string]struct{}, len(files))
	for _, f := range files {
		if f.UserID != nil && *f.UserID == userID {
			owned[f.ID] = struct{}{}
		}
	}
	for _, id := range fileIDs {
		if _, ok := owned[id]; !ok {
			return ErrNoSuchFile
		}
	}
	return nil
}

// checkBlocked returns ErrYouHaveBeenBlocked when blockerID has blocked
// blockeeID. BlockingRepo未設定ならskip。
func (s *CreateService) checkBlocked(blockerID, blockeeID string) error {
	if s.blockingRepo == nil {
		return nil
	}
	blocked, err := s.blockingRepo.Exists(blockerID, blockeeID)
	if err != nil {
		return err
	}
	if blocked {
		return ErrYouHaveBeenBlocked
	}
	return nil
}

// checkRenoteOutsideOfChannel resolves the channel referenced by channelID
// and rejects renoting outside of it when the channel forbids it.
// ChannelRepo未設定ならskip (strictチェック不能として許可側に倒す)。
func (s *CreateService) checkRenoteOutsideOfChannel(channelID string) error {
	if s.channelRepo == nil {
		return nil
	}
	ch, err := s.channelRepo.FindByID(channelID)
	if err != nil {
		// チャンネル不明時は TS 側は NO_SUCH_CHANNEL を投げるが、本経路は
		// 既に renote ターゲットが作られている (= channel は存在した時点が
		// ある) 前提なので、取得失敗は allow 側に倒す。
		return nil
	}
	if !ch.AllowRenoteToExternal {
		return ErrCannotRenoteOutsideOfChannel
	}
	return nil
}

// NoteMaterializer promotes a relay-delivered note out of the ephemeral store
// into a real database row (#2332)。実装は core/ephemeral.Materializer。
type NoteMaterializer interface {
	EnsureNote(ctx context.Context, noteID string) (*model.Note, error)
}

// SetNoteMaterializer attaches the ephemeral-note materializer. Optional.
func (s *CreateService) SetNoteMaterializer(m NoteMaterializer) {
	s.materializer = m
}

// materializeIfMissing promotes an ephemeral note only when the database
// lookup already failed.
//
// 通常のノートでは Redis を一切引かないので、ホットパスに追加コストが無い。
func (s *CreateService) materializeIfMissing(noteID string, lookupErr error) bool {
	if lookupErr == nil || s.materializer == nil {
		return false
	}
	// **DB 障害では materialize しない** (#2799)。not-found でない error は
	// materialize しても直らないのに、ephemeral store の引きが 1 回余分に走る。
	if !repository.IsNotFound(lookupErr) {
		return false
	}
	_, err := s.materializer.EnsureNote(context.Background(), noteID)
	return err == nil
}

// authorDeletedLocally reports whether n was written by a local user who
// deleted their account and whose row was kept (canPurgeAccount=false).
// relation が未取得 (nil) の author は退会していないものとして扱う。
func authorDeletedLocally(n *model.Note) bool {
	return n != nil && n.User != nil && n.User.IsDeleted && n.User.IsLocal()
}
