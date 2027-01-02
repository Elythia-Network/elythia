package role

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/effectivepolicy"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

var (
	// ErrRoleNotFound is returned when the target role does not exist.
	ErrRoleNotFound = errors.New("role not found")
	// ErrAlreadyAssigned is returned when the user already has the role.
	ErrAlreadyAssigned = errors.New("role already assigned")
	// ErrNotAssigned is returned when the user does not have the role.
	ErrNotAssigned = errors.New("role not assigned")
	// ErrSelfGrantableprivilege is returned when a conditional role would hand
	// out administrator / moderator on a condition the user can satisfy alone.
	//
	// **管理画面は条件を並べるだけ (#3037)。** `isCat` にチェックを入れた
	// 管理者ロールを作るのは操作としてはごく簡単だが、そのロールは
	// **「猫と名乗る」だけで誰でも取れる**。作った側は「条件を満たす人に
	// 配る」つもりで、「誰でも自分で満たせる条件」だとは気付きにくい。
	//
	// **upstream は弾かない** (`RoleService` は target と condFormula の
	// 組み合わせを検査しない) が、そちらには合わせない。
	ErrSelfGrantablePrivilege = errors.New("conditional role cannot grant administrator or moderator on a self-satisfiable condition")
)

// checkConditionalPrivilege rejects a conditional role that grants
// administrator / moderator on a condition the user controls.
//
// **攻撃者が条件を満たすアカウントを用意できないときだけ通す。** 実質的に
// 残るのは `roleAssignedTo` で手動ロールを参照する形だけで、そこは
// `RoleGrantsPrivilegeIndirectly` が「誰が配れるか」を別に見る。
//
// **アカウントの年齢は barrier に数えない (#3045)。** 攻撃者はいくらでも
// 待てるので「1 年以上前に作られたローカル利用者は全員モデレーター」は
// 運営者の判断ではなく「登録して 1 年待った人は全員モデレーター」になる。
// 詳細は `condLeafAgeBased`。
func checkConditionalPrivilege(target model.RoleTarget, condFormula, policies []byte, isModerator, isAdministrator bool) error {
	if target != model.RoleTargetConditional {
		return nil
	}
	if !isModerator && !isAdministrator && !grantsPrivilegedPolicy(policies) {
		return nil
	}
	if len(condFormula) == 0 {
		return nil
	}
	var f CondFormula
	if err := json.Unmarshal(condFormula, &f); err != nil {
		// **読めない式は判定できない。** ここで通すと、壊れた JSON を送る
		// だけで検査を迂回できる。
		return ErrSelfGrantablePrivilege
	}
	if CondDependsOnUserControlledValue(f) {
		return ErrSelfGrantablePrivilege
	}
	return nil
}

// RoleGrantsPrivilegeIndirectly reports whether assigning roleID hands the
// member administrator / moderator / a privileged policy through some
// conditional role that keys off `roleAssignedTo`.
//
// **`checkConditionalPrivilege` と `requireCanEditRoleMembers` の隙間を塞ぐ
// (#3037 レビュー 2 周目)。** 前者は「利用者本人が条件を満たせるか」、後者は
// 「そのロール自身が管理者ロールか」しか見ない。だから
//
//	staff            = 手動 / 権限なし / canEditMembersByModerator: true
//	conditional-boss = 条件つき / isAdministrator: true
//	                   condFormula: {"type":"roleAssignedTo","roleId":"staff"}
//
// という 2 つを作ると、**モデレーターが `staff` を自分に付けるだけで管理者に
// なれる**。`roleAssignedTo` は「誰かが配る必要がある」ので自己付与判定は
// 通るし、`staff` 自身は管理者ロールではないので付け外しの判定も通る。
//
// 判定できないときは true を返す (fail-closed)。ロールを列挙できない窓で
// 付け外しを通すと、まさにこの昇格が成立する。
func (s *Service) RoleGrantsPrivilegeIndirectly(roleID string) (bool, error) {
	if roleID == "" {
		return false, nil
	}
	roles, err := s.listRolesCached()
	if err != nil {
		return true, err
	}
	for _, r := range roles {
		if r == nil || r.Target != model.RoleTargetConditional {
			continue
		}
		if !r.IsAdministrator && !r.IsModerator && !grantsPrivilegedPolicy(r.Policies) {
			continue
		}
		if len(r.CondFormula) == 0 {
			continue
		}
		var f CondFormula
		if err := json.Unmarshal(r.CondFormula, &f); err != nil {
			// **読めない式は判定できない。** 特権を配る条件つきロールなので
			// 拒否側へ倒す (`checkConditionalPrivilege` と同じ扱い)。
			return true, nil
		}
		for _, referenced := range CondReferencedRoleIDs(f) {
			if referenced == roleID {
				return true, nil
			}
		}
	}
	return false, nil
}

// Policy key constants. requiredRolePolicy gate 経路 (HasRolePolicy / 各 endpoint
// での policy 文字列参照) で typo を防ぐため定数化する。新規 policy-gated
// endpoint を追加する際はここに対応 const を生やしてから call site で使う。
const (
	// PolicyCanCreateChannel gates /api/channels/create (upstream Misskey
	// #17121 / triage #1012)。
	PolicyCanCreateChannel = "canCreateChannel"

	// 以下は #1020 audit で middleware gate に昇格したもの。実 enforcement は
	// internal/server/middleware/role_policy.go の RequireRolePolicy 経由。
	// default 値はいずれも role_service.go の DefaultPolicies() を参照。
	PolicyCanSearchNotes     = "canSearchNotes"
	PolicyCanSearchUsers     = "canSearchUsers"
	PolicyCanUseTranslator   = "canUseTranslator"
	PolicyCanInvite          = "canInvite"
	PolicyCanImportFollowing = "canImportFollowing"
	PolicyCanImportBlocking  = "canImportBlocking"
	PolicyCanImportMuting    = "canImportMuting"
	PolicyCanImportUserLists = "canImportUserLists"
	PolicyCanImportAntennas  = "canImportAntennas"

	// 以下は #1024 でフィールド単位 gate に使う policy key。endpoint 全体の
	// access 拒否ではなく、特定 field (avatarId / bannerId / note watermark
	// 等) の更新を拒否する経路で使う。Misskey TS は restrictedByRole error
	// で reject、mk-go も apierr.RestrictedByRole で同 shape を返す。
	PolicyCanPublicNote     = "canPublicNote"
	PolicyCanUpdateBioMedia = "canUpdateBioMedia"
	// PolicyAlwaysMarkNsfw — true なら user の drive upload を強制 NSFW 化
	// し、isSensitive=false への変更も拒否する。#1028 で drive service /
	// i/update gate と共に enforcement 追加。
	PolicyAlwaysMarkNsfw = "alwaysMarkNsfw"

	// 以下は分割アップロード (#2313) の gate。mk-go 独自 policy で upstream
	// Misskey には対応するものが無い。enforcement は core/drive の chunked
	// upload service 側。セッションは「開いたまま放置」で S3 の未完了
	// マルチパートアップロードを溜められるので、可否だけでなく同時数と
	// 未完了バイト数にも上限を置く。
	PolicyCanUseChunkedUpload                = "canUseChunkedUpload"
	PolicyChunkedUploadMaxConcurrentSessions = "chunkedUploadMaxConcurrentSessions"
	PolicyChunkedUploadMaxPendingMb          = "chunkedUploadMaxPendingMb"

	// カスタム絵文字申請の期間上限 (#2958、mk-go 独自)。**0 は無制限**。
	// ローリング期間 (過去 24 時間 / 7 日 / 30 日) で数える。
	//
	// 既存の短時間レート制限は連打防止として残す — あちらは「1 時間に何回
	// 叩けるか」で、こちらは「長期間にわたって審査キューへ何件積めるか」を
	// 見るので守備範囲が違う。
	PolicyEmojiApplicationMaxPerDay   = "emojiApplicationMaxPerDay"
	PolicyEmojiApplicationMaxPerWeek  = "emojiApplicationMaxPerWeek"
	PolicyEmojiApplicationMaxPerMonth = "emojiApplicationMaxPerMonth"

	// 同時に審査待ちにできる件数 (#2977、mk-go 独自)。**0 は無制限**。
	//
	// **上の期間上限とは数え方が逆で、絞っているものも違う。** こちらは
	// pending だけを数えるので**却下・取り下げ・承認で枠が戻る**。期間上限が
	// 絞るのは「出せる総量」、こちらが絞るのは「モデレーターが見る一覧の長さ」。
	PolicyEmojiApplicationMaxPending = "emojiApplicationMaxPending"

	// PolicyOptOutNotificationTypes は mk-go 独自 (#2898)。ロール単位で
	// 受け取らない通知タイプを列挙する。**集約は intersection** —
	// aggregatePolicyValues の []string 既定 (set union) と逆向きなので、
	// key 名で分岐している。
	PolicyOptOutNotificationTypes = "optOutNotificationTypes"

	// 以下は #1025 で admin 系 endpoint の gate に使う policy key。upstream
	// Misskey TS は ApiCallService.ts で requiredRolePolicy のみで gate し
	// (requireModerator/Admin flag は admin/emoji や avatar-decorations に
	// 付いていない)、admin role 持ちのみ自動 bypass する semantics。mk-go も
	// middleware.RequireRolePolicy 経由で同 挙動に揃える。
	PolicyCanManageCustomEmojis = "canManageCustomEmojis"

	// PolicyCanRequestCustomEmojis gates who may *request* a custom emoji
	// (#2934 / #2935). canManageCustomEmojis を持つ人は申請ではなく直接
	// 登録できるので、この policy は「登録はできないが頼める人」を表す。
	PolicyCanRequestCustomEmojis     = "canRequestCustomEmojis"
	PolicyCanManageAvatarDecorations = "canManageAvatarDecorations"

	// PolicyCanUseEmojiAsAvatarDecoration gates whether a user may overlay a
	// local custom emoji on their own avatar (#2975). mk-go 独自で upstream に
	// 対応キーは無い。**個数はこの policy では見ない** — 既存の
	// avatarDecorationLimit に合算する。
	PolicyCanUseEmojiAsAvatarDecoration = "canUseEmojiAsAvatarDecoration"

	// PolicyCanSearchIPHistory gates who may look up which local accounts were
	// seen from a given IP (#3104). mk-go 独自で upstream に対応キーは無い。
	//
	// **既定は false = 管理者のみ。** upstream の `admin/get-user-ips` は
	// `requireAdmin: true` で、同じ「利用者 ↔ IP の対応」を扱う。既定で
	// モデレーターへ開くと、同じ機密情報に既存より緩い経路を新設することになる
	// (`perm-check` は upstream にある endpoint しか見ないので検出されない)。
	// route は `RequireModerator` と併用するので、policy を有効にしても
	// モデレーター未満には開かない。
	PolicyCanSearchIPHistory = "canSearchIpHistory"

	// PolicyCanEditNote gates whether a user may edit their own notes
	// (`notes/update`, #4319). mk-go 独自で upstream に対応キーは無い
	// (本家はノートの編集を持たない)。既定は true。
	PolicyCanEditNote = "canEditNote"

	// 以下は #1026 で timeline endpoint の gate に使う policy key。匿名アクセス
	// 可な経路 (local-timeline / global-timeline) と認証必須経路 (hybrid-
	// timeline) の両方で使う。upstream Misskey TS は handler 内で
	// `getUserPolicies(me ? me.id : null)` を呼んで匿名なら base policies の
	// 値を見る pattern (空文字 userID で同等)。
	PolicyLtlAvailable = "ltlAvailable"
	PolicyGtlAvailable = "gtlAvailable"

	// PolicyCanDeleteAccount gates a user's own i/delete-account request.
	// Administrators do not bypass this policy.
	PolicyCanDeleteAccount = "canDeleteAccount"

	// PolicyCanPurgeAccount controls whether self-delete may physically remove
	// the user and profile rows. Administrators do not bypass this policy.
	PolicyCanPurgeAccount = "canPurgeAccount"
)

// roleCacheTTL は GetUserRoles キャッシュの有効期限。Misskey TS 同等の
// admin 操作 (admin/roles/* 経路) は頻度が低いので、5 分に揃えて
// IsAdministrator / IsModerator / GetUserPolicies の DB 負荷を消す
// (#300 3-5)。
const roleCacheTTL = 5 * time.Minute

// conditionalRoleErrorCacheTTL briefly caches conditional-role lookup errors
// to bound repeated repository reads while allowing recovery checks promptly.
const conditionalRoleErrorCacheTTL = time.Second

// maxConditionalRoleErrorCacheEntries caps the existing role-cache map size
// when admitting new conditional-error entries. Successful snapshots keep their policy.
const maxConditionalRoleErrorCacheEntries = 1024

// maxUserRoleCacheEntries caps the per-user role cache. 5 分 (roleCacheTTL) の間に
// 権限を見る利用者の数より十分に大きく取る。あふれても、捨てた利用者のロールを次に
// 引き直すだけ。
const maxUserRoleCacheEntries = 20000

// roleCacheEntry は per-user の roles snapshot + 失効時刻。
type roleCacheEntry struct {
	// snapshot は roles と activeAssignments の組。**1 回の ListByUser から共に
	// 積まれる**ので、2 者の整合性が壊れることがなく、解決は 1 query で済む。
	snapshot  userRoleSnapshot
	expiresAt time.Time
}

type roleListFlight struct {
	epoch uint64
	done  chan struct{}
}

func cloneRole(role *model.Role) *model.Role {
	if role == nil {
		return nil
	}
	cloned := *role
	if role.Color != nil {
		color := *role.Color
		cloned.Color = &color
	}
	if role.IconURL != nil {
		iconURL := *role.IconURL
		cloned.IconURL = &iconURL
	}
	if role.CondFormula != nil {
		cloned.CondFormula = make(datatypes.JSON, len(role.CondFormula))
		copy(cloned.CondFormula, role.CondFormula)
	}
	if role.Policies != nil {
		cloned.Policies = make(datatypes.JSON, len(role.Policies))
		copy(cloned.Policies, role.Policies)
	}
	return &cloned
}

func cloneRoles(roles []*model.Role) []*model.Role {
	if roles == nil {
		return nil
	}
	cloned := make([]*model.Role, len(roles))
	for i, role := range roles {
		cloned[i] = cloneRole(role)
	}
	return cloned
}

// userRoleSnapshot は 1 ユーザーの role 解決結果: 解決済み roles と、それを支える
// active manual assignment。
//
// **2 つを返す。1 回で読む。** assignment の唯一の供給源は `ListByUser` なので、
// roles と同じ操作で読むことが「policy 解決が 1 query のまま」という性質と、
// 「片方にだけ現れる role がない」という整合性を同時に守る。
type userRoleSnapshot struct {
	roles             []*model.Role
	activeAssignments []activeRoleAssignment
	conditionalErr    error
}

// clone は cache entry と呼び出し側のどちらかが他の変更を観測しないよう値を複製
// する（GetUserRoles が roles に対してやっていたことと同じ）。
func (s userRoleSnapshot) clone() userRoleSnapshot {
	return userRoleSnapshot{
		roles:             cloneRoles(s.roles),
		activeAssignments: cloneActiveRoleAssignments(s.activeAssignments),
		conditionalErr:    s.conditionalErr,
	}
}

// Service manages roles and role assignments.
type Service struct {
	roleRepo       repository.RoleRepository
	assignmentRepo repository.RoleAssignmentRepository
	metaRepo       repository.MetaRepository
	idGen          id.Generator
	// serverMaxFileSizeMb は config.maxFileSize を MB 換算した server 全体の
	// upload 上限。GetUserPolicies の maxFileSizeMb を upstream #17389 同様に
	// この値で cap する (0 なら cap しない、router で配線)。
	serverMaxFileSizeMb int
	// userRepo は drop-in 互換 (#785) のため optional に注入される。
	// Misskey TS upstream で signup された root user は user.isRoot=true で
	// 識別され meta.rootUserId は set されない。drop-in で TS DB を引き継いだ
	// mk-go は meta.rootUserId が nil → isRootUser false → admin path で 403
	// となる regression を防ぐため、user.isRoot フラグを fallback として
	// 確認する。本番経路 (mk-go pure) では meta.rootUserId が常に set される
	// ので setter で wire しなくても挙動は変わらない (= 後方互換性は保たれる)。
	userRepo repository.UserRepository

	// userRoleCache は GetUserRoles 結果の per-user TTL キャッシュ。
	// Assign / Unassign で
	// 当該 userID を、Delete (role 削除) で全 entry を invalidate する。
	// admin/roles/update が roleRepo を直接叩く経路は TTL でしかカバー
	// できないが、roleCacheTTL = 5 min で staleness は bounded (#300 3-5)。
	// invalidationHook は**ローカルの**変更でキャッシュを落とした後に呼ぶ。
	// 複数ワーカー構成 (`MK_ONLY_SERVER` / `MK_ONLY_QUEUE`) では、これを繋がない
	// と剥奪を受け付けなかった側のノードで最大 roleCacheTTL のあいだ古いロールが
	// 通り続ける。配線は internal/server の wiring_cache_invalidation.go (`internal:rolesUpdated`)。
	invalidationHook func()

	userRoleCacheMu sync.RWMutex
	userRoleCache   map[string]*roleCacheEntry
	// userRoleCacheSweptAt は、期限切れの entry を最後に掃いた時刻。
	userRoleCacheSweptAt time.Time
	userRoleEpoch        map[string]uint64
	userRoleFlights      map[string]int
	allUserRoleEpoch     uint64

	// rolesListCache は roleRepo.List() 結果の TTL キャッシュ (#1030)。
	// evaluateConditionalRoles から呼ばれて全 role を fetch する経路で、cache
	// miss 時に毎リクエスト全 role を DB から取ってしまう問題への対策。
	// 上流 Misskey TS の rolesCache (= RoleService の global) と等価。
	// userRoleCache (per-user) は同じ TTL 内で先に hit するので、本 cache が
	// fire するのは cache miss / TTL 失効 / conditional role 評価が要る user
	// に限られる。Create / UpdateFields / Delete で flush する。
	//
	rolesListMu        sync.RWMutex
	rolesListEpoch     uint64
	rolesListCache     []*model.Role
	rolesListExpiresAt time.Time
	rolesListFlight    *roleListFlight

	// roleAssignNotifier は local public role 割当時に被割当ユーザーへ
	// 'roleAssigned' 通知を送る (#1559)。循環依存を避けるため interface で
	// 受け取る (実装は core/notification.Hook)。nil なら通知しない。
	roleAssignNotifier RoleAssignNotifier

	// policyProviderMu は policyProviders を guard する。登録は wire-time の
	// 書き込みのみで、解決の hot path は RLock で snapshot を取る。
	policyProviderMu sync.RWMutex
	// policyProviders は plugin name でソートされた不変の登録一覧。
	// snapshotPolicyProviders が防御的コピーを返す (caller は書き換え不可)。
	policyProviders []policyProvider
	// effectivePolicyProviderCacheEntries はproviderごとの成功結果LRU上限。
	// wire-timeに設定し、未設定または非正値なら既定値を使う。
	effectivePolicyProviderCacheEntries int
	// policyReplacementConflicts は unchecked の本番経路でも置換競合を運用ログへ
	// 届ける。logger は Service 構築時の default を保持する。
	policyReplacementConflicts policyReplacementConflictRuntime
	// policyOverrides は、ロールごとの解析済みの policies。
	policyOverrides policyOverrideMemo
}

// RoleAssignNotifier records a 'roleAssigned' notification on role assignment
// (#1559)。実装は core/notification。
type RoleAssignNotifier interface {
	OnRoleAssigned(userID, roleID string)
}

// SetRoleAssignNotifier wires the notifier used by Assign to send a
// 'roleAssigned' notification for public roles (upstream RoleService.assign)。
func (s *Service) SetRoleAssignNotifier(n RoleAssignNotifier) {
	s.roleAssignNotifier = n
}

// NewService constructs a RoleService.
func NewService(
	roleRepo repository.RoleRepository,
	assignmentRepo repository.RoleAssignmentRepository,
	metaRepo repository.MetaRepository,
	idGen id.Generator,
) *Service {
	return &Service{
		roleRepo:                            roleRepo,
		assignmentRepo:                      assignmentRepo,
		metaRepo:                            metaRepo,
		idGen:                               idGen,
		userRoleCache:                       make(map[string]*roleCacheEntry),
		userRoleEpoch:                       make(map[string]uint64),
		userRoleFlights:                     make(map[string]int),
		effectivePolicyProviderCacheEntries: defaultEffectivePolicyProviderCacheEntries,
		policyReplacementConflicts:          newPolicyReplacementConflictRuntime(),
	}
}

// SetEffectivePolicyProviderCacheEntries sets the successful-result LRU limit
// for each effective-policy provider. It is intended for startup wiring.
func (s *Service) SetEffectivePolicyProviderCacheEntries(entries int) {
	if entries <= 0 {
		entries = defaultEffectivePolicyProviderCacheEntries
	}
	s.policyProviderMu.Lock()
	defer s.policyProviderMu.Unlock()
	s.effectivePolicyProviderCacheEntries = entries
	for i := range s.policyProviders {
		runtime := s.policyProviders[i].runtime
		runtime.cacheMu.Lock()
		runtime.cacheEntries = entries
		runtime.trimCache()
		runtime.cacheMu.Unlock()
	}
}

// SetUserRepo wires a UserRepository so isRootUser can fall back to the
// user.isRoot column for drop-in compatibility with Misskey TS DBs that
// don't populate meta.rootUserId (#785). Optional; when nil the service
// behaves as before (meta.rootUserId-only check).
//
// 想定は wire-time only (server.setupRoutes 経由)。HTTP リスナー起動後の
// 再代入は isRootUser 側の concurrent read と race するので呼ばないこと。
func (s *Service) SetUserRepo(r repository.UserRepository) {
	s.userRepo = r
}

// InvalidateUserRoleCache drops the cached role list for userID. Out-of-band
// admin paths (e.g. role mutation via repo) can call this to force a refresh.
func (s *Service) InvalidateUserRoleCache(userID string) {
	if userID == "" {
		return
	}
	s.userRoleCacheMu.Lock()
	defer s.userRoleCacheMu.Unlock()
	if s.userRoleFlights[userID] > 0 {
		s.userRoleEpoch[userID]++
	} else {
		delete(s.userRoleEpoch, userID)
	}
	delete(s.userRoleCache, userID)
}

// InvalidateAllRoleCaches drops every cached entry. Used when a role is
// deleted (we don't know which users were assigned without an extra DB hit,
// so the simplest safe action is to flush the whole cache). 全 user role
// cache に加え roleRepo.List() cache (#1030) も flush する。
func (s *Service) InvalidateAllRoleCaches() {
	s.userRoleCacheMu.Lock()
	s.allUserRoleEpoch++
	clear(s.userRoleCache)
	clear(s.userRoleEpoch)
	s.userRoleCacheMu.Unlock()

	s.rolesListMu.Lock()
	defer s.rolesListMu.Unlock()
	s.rolesListEpoch++
	s.rolesListCache = nil
	s.rolesListExpiresAt = time.Time{}
}

// listRolesCached returns the role list backed by a single-slot TTL cache
// (#1030). roleRepo.List() 直接 access の代替で、evaluateConditionalRoles の
// hot path で全 role fetch を amortize する。TTL 失効 / cache miss 時のみ
// roleRepo.List() を叩く。
//
// Create / UpdateFields / Delete で cache invalidate する設計だが、外部経路
// (admin/roles の直接 repo 更新等) は TTL でしか cover できない。
// roleCacheTTL = 5 min で staleness は bounded (= userRoleCache と同 trade-off)。
//
// Cache entries are immutable snapshots. Repository results are cloned before
// publication and every return receives a separate deep clone.
func (s *Service) listRolesCached() ([]*model.Role, error) {
	for {
		s.rolesListMu.RLock()
		if s.rolesListCache != nil && time.Now().Before(s.rolesListExpiresAt) {
			roles := s.rolesListCache
			s.rolesListMu.RUnlock()
			return cloneRoles(roles), nil
		}
		s.rolesListMu.RUnlock()

		s.rolesListMu.Lock()
		if s.rolesListCache != nil && time.Now().Before(s.rolesListExpiresAt) {
			roles := s.rolesListCache
			s.rolesListMu.Unlock()
			return cloneRoles(roles), nil
		}
		epoch := s.rolesListEpoch
		if flight := s.rolesListFlight; flight != nil && flight.epoch == epoch {
			done := flight.done
			s.rolesListMu.Unlock()
			<-done
			continue
		}
		flight := &roleListFlight{epoch: epoch, done: make(chan struct{})}
		s.rolesListFlight = flight
		s.rolesListMu.Unlock()

		roles, err := s.roleRepo.List()
		snapshot := cloneRoles(roles)

		s.rolesListMu.Lock()
		if err == nil && s.rolesListEpoch == epoch {
			s.rolesListCache = snapshot
			s.rolesListExpiresAt = time.Now().Add(roleCacheTTL)
		}
		if s.rolesListFlight == flight {
			s.rolesListFlight = nil
		}
		close(flight.done)
		s.rolesListMu.Unlock()
		return cloneRoles(snapshot), err
	}
}

// resolveUserRoleSnapshot resolves the user's active roles and their active
// manual assignments, serving the per-user cache when it is warm.
//
// **戻り値は常に cache と非共有の複製。** 呼び出し側が書き換えても cache は
// 変わらない。
//
// **partial snapshot を返さない。** `ListByUser` が失敗したら roles も
// activeAssignments も一切埋めずに error を返す。片方だけ返すと、plugin には
// 「その role に active な assignment が無い」という嘘が見える。
func (s *Service) resolveUserRoleSnapshot(userID string) (userRoleSnapshot, error) {
	if userID == "" {
		return userRoleSnapshot{roles: nil, activeAssignments: []activeRoleAssignment{}}, nil
	}
	s.userRoleCacheMu.RLock()
	if entry := s.userRoleCache[userID]; entry != nil && time.Now().Before(entry.expiresAt) {
		snapshot := entry.snapshot.clone()
		s.userRoleCacheMu.RUnlock()
		return snapshot, nil
	}
	s.userRoleCacheMu.RUnlock()
	epoch := s.beginUserRoleFlight(userID)
	defer s.finishUserRoleFlight(userID)

	// **唯一の読取点。** roles と activeAssignments はこの 1 回から共に作られる。
	assignments, err := s.assignmentRepo.ListByUser(userID)
	if err != nil {
		return userRoleSnapshot{}, err
	}
	return s.publishUserRoleSnapshot(userID, assignments, epoch), nil
}

// userRoleFlightEpoch is the invalidation state seen when a read started.
type userRoleFlightEpoch struct {
	all  uint64
	user uint64
}

// beginUserRoleFlight records that a read of userID's assignments is starting.
// The caller must call finishUserRoleFlight once the result is published.
func (s *Service) beginUserRoleFlight(userID string) userRoleFlightEpoch {
	s.userRoleCacheMu.Lock()
	defer s.userRoleCacheMu.Unlock()
	s.userRoleFlights[userID]++
	return userRoleFlightEpoch{all: s.allUserRoleEpoch, user: s.userRoleEpoch[userID]}
}

// PrimeUserRoles fills the per-user role cache for the users of a list that are
// not cached yet, reading their assignments with one query. A failed read
// leaves the cache as it was; GetUserRoles then reads user by user and reports
// the error.
func (s *Service) PrimeUserRoles(userIDs []string) {
	missing := s.uncachedRoleUsers(userIDs)
	if len(missing) < 2 {
		// 1 人なら GetUserRoles が引くのと同じ 1 本で済む。
		return
	}
	epochs := make(map[string]userRoleFlightEpoch, len(missing))
	for _, userID := range missing {
		epochs[userID] = s.beginUserRoleFlight(userID)
		defer s.finishUserRoleFlight(userID)
	}
	rows, err := s.assignmentRepo.ListByUsers(missing)
	if err != nil {
		slog.Warn("role: batch read of assignments failed", "users", len(missing), "err", err)
		return
	}
	byUser := make(map[string][]*model.RoleAssignment, len(missing))
	for _, a := range rows {
		byUser[a.UserID] = append(byUser[a.UserID], a)
	}
	s.warmConditionalRoleUsers(missing)
	for _, userID := range missing {
		s.publishUserRoleSnapshot(userID, byUser[userID], epochs[userID])
	}
}

// uncachedRoleUsers returns the distinct non-empty ids without a live cache entry.
func (s *Service) uncachedRoleUsers(userIDs []string) []string {
	now := time.Now()
	missing := make([]string, 0, len(userIDs))
	seen := make(map[string]struct{}, len(userIDs))
	s.userRoleCacheMu.RLock()
	defer s.userRoleCacheMu.RUnlock()
	for _, userID := range userIDs {
		if _, dup := seen[userID]; dup || userID == "" {
			continue
		}
		seen[userID] = struct{}{}
		if entry := s.userRoleCache[userID]; entry != nil && now.Before(entry.expiresAt) {
			continue
		}
		missing = append(missing, userID)
	}
	return missing
}

// warmConditionalRoleUsers loads the users that evaluateConditionalRoles is
// about to look up into the user cache with one query.
//
// 結果は直接使わない。まとめ読みはレプリカから読むことがあり、更新された直後の
// 利用者を古い行で評価しないための判定は CachedUserRepository が持っている。
func (s *Service) warmConditionalRoleUsers(userIDs []string) {
	if s.userRepo == nil {
		return
	}
	roles, err := s.listRolesCached()
	if err != nil || !hasConditionalRole(roles) {
		return
	}
	if _, err := s.userRepo.FindManyByIDs(userIDs); err != nil {
		slog.Warn("role: batch read of users failed", "users", len(userIDs), "err", err)
	}
}

func hasConditionalRole(roles []*model.Role) bool {
	return slices.ContainsFunc(roles, func(r *model.Role) bool {
		return r != nil && r.Target == model.RoleTargetConditional
	})
}

// publishUserRoleSnapshot builds the snapshot from the active assignments of
// userID and caches it unless an invalidation happened since epoch was taken.
func (s *Service) publishUserRoleSnapshot(userID string, assignments []*model.RoleAssignment, epoch userRoleFlightEpoch) userRoleSnapshot {
	assignedRoles := make([]*model.Role, 0, len(assignments))
	for _, a := range assignments {
		if a.Role != nil {
			assignedRoles = append(assignedRoles, a.Role)
		}
	}
	activeAssignments := activeRoleAssignmentsFrom(assignments)

	// Conditional role 評価: 全 role を fetch して target=conditional のみを
	// formula 評価で絞り込む。assigned roles と matched conditional の和集合
	// を返す。upstream TS の getUserRoles と同じ順 (assigned が先)。
	//
	// 条件付きロールの入力を確認できないときも、既存の GetUserRoles 向けに
	// 手動割当ロールの結果は返す。不完全な snapshot は短い TTL で保持し、
	// checked consumer へ conditionalErr をそのまま伝える。
	condRoles, conditionalErr := s.evaluateConditionalRoles(userID, assignedRoles)
	roles := append(assignedRoles, condRoles...)

	// #2106 S5: cache 失効を「TTL」と「最も早い assignment expiresAt」の min にする。
	// ListByUser は fetch 時点で有効な assignment しか返さないが、TTL 中に期限切れに
	// なる time-limited assignment はそのまま cache に残り、最大 roleCacheTTL の間
	// role/policy として効き続けてしまう (upstream は getUserAssigns で read 毎に
	// expiresAt を再 filter)。entry を soonest expiry で drop すれば、次 read が
	// 再 fetch して DB filter が期限切れ assignment を除外する。
	now := time.Now()
	cacheExpiry := now.Add(roleCacheTTL)
	for _, a := range assignments {
		if a.ExpiresAt != nil && a.ExpiresAt.Before(cacheExpiry) {
			cacheExpiry = *a.ExpiresAt
		}
	}
	if conditionalErr != nil {
		errorExpiry := now.Add(conditionalRoleErrorCacheTTL)
		if errorExpiry.Before(cacheExpiry) {
			cacheExpiry = errorExpiry
		}
	}

	snapshot := userRoleSnapshot{roles: roles, activeAssignments: activeAssignments, conditionalErr: conditionalErr}
	s.userRoleCacheMu.Lock()
	if s.allUserRoleEpoch == epoch.all && s.userRoleEpoch[userID] == epoch.user {
		mayPublish := true
		if conditionalErr != nil {
			existing := s.userRoleCache[userID]
			if existing != nil &&
				time.Now().Before(existing.expiresAt) && existing.snapshot.conditionalErr == nil {
				// 遅れて完了した失敗取得で、新しい成功スナップショットを上書きしない。
				mayPublish = false
			}
			if existing == nil && len(s.userRoleCache) >= maxConditionalRoleErrorCacheEntries {
				// 共通 cache の上限に達した場合、新しいキーの失敗結果は negative cache しない。
				mayPublish = false
			}
		}
		if mayPublish {
			s.trimUserRoleCacheLocked(userID, now)
			s.userRoleCache[userID] = &roleCacheEntry{snapshot: snapshot.clone(), expiresAt: cacheExpiry}
		}
	}
	s.userRoleCacheMu.Unlock()
	return snapshot.clone()
}

// trimUserRoleCacheLocked makes room for the entry of userID: it drops the
// expired entries at most once per roleCacheTTL, and an arbitrary entry when
// the cache is full. The caller holds userRoleCacheMu.
//
// 期限切れの entry は、同じ利用者をもう一度引くまで残る。受信したノートの著者の
// ように、二度と引かない利用者も引くので、掃かないと増え続ける (#4557)。
func (s *Service) trimUserRoleCacheLocked(userID string, now time.Time) {
	if now.Sub(s.userRoleCacheSweptAt) >= roleCacheTTL {
		s.userRoleCacheSweptAt = now
		for id, e := range s.userRoleCache {
			if !now.Before(e.expiresAt) {
				delete(s.userRoleCache, id)
			}
		}
	}
	if _, ok := s.userRoleCache[userID]; ok {
		return
	}
	for id := range s.userRoleCache {
		if len(s.userRoleCache) < maxUserRoleCacheEntries {
			return
		}
		delete(s.userRoleCache, id)
	}
}

// GetUserRoles returns all active roles applied to the user. The returned
// slice is the union of (a) manually assigned roles that have not expired
// and (b) `target=conditional` roles whose `condFormula` evaluates to true
// for the user. Mirrors upstream Misskey TS `RoleService.getUserRoles` so
// admin-authored conditional roles (e.g. "base role for all local users")
// take effect at gate sites like HasRolePolicy (#1020).
//
// 結果は roleCacheTTL 期間 in-memory にキャッシュされる (#300 3-5)。
// Conditional 評価結果も同じ cache に乗るので、user の followers/notes
// count などが変動しても最大 5 分の反映遅延がある点に注意 (= upstream TS
// と同じ trade-off)。
//
// **active manual assignment も同時に解決している**が、この公開 API は外へ返さない。
// assignment を露出するのは resolveUserRoleSnapshot を直接使う effective policy
// 解決だけ。
func (s *Service) GetUserRoles(userID string) ([]*model.Role, error) {
	snapshot, err := s.resolveUserRoleSnapshot(userID)
	if err != nil {
		return nil, err
	}
	return snapshot.roles, nil
}

func (s *Service) finishUserRoleFlight(userID string) {
	s.userRoleCacheMu.Lock()
	defer s.userRoleCacheMu.Unlock()
	s.userRoleFlights[userID]--
	if s.userRoleFlights[userID] == 0 {
		delete(s.userRoleFlights, userID)
		delete(s.userRoleEpoch, userID)
	}
}

// activeRoleAssignment は active な手動role assignment と、その role の組。role cache
// entry の隣で保持し、effective policy の解決が plugin へ渡す assignment 同一性を表す。
type activeRoleAssignment struct {
	roleID       string
	assignmentID string
}

// activeRoleAssignmentsFrom は active manual assignment を「1 role につき高々 1 件」
// に還元する。
//
// **`Role` が nil なら入れない。** role 行を消した orphan assignment は resolved roles
// からも落ちるので、入れないと「置換対象なのに native contribution の無い role」になる。
//
// **conditional role は入れない。** `role_assignment` の行は手動割り当てだけが持つので、
// `target=conditional` の role を指す行はロールを manual → conditional に切り替えた
// 直後などの残骸であり、置換対象にならない。`target` が空文字のものは通す — DB の
// `role_target` は既定 `manual` なので、「conditional ではない」を読めば本番と一致する。
//
// **同じ role が複数行あれば assignment ID の最小値 1 件だけを残す。** `Assign` は先に
// `Exists` を見るので通常 1 行しか無いが、1 対 1 の置換が成立するには「active な手動
// ロールにつき assignment は 1 つ」であることが host の**保証**になっている必要がある。
// 決まっていないと置換対象が一意に定まらない。
func activeRoleAssignmentsFrom(assignments []*model.RoleAssignment) []activeRoleAssignment {
	out := make([]activeRoleAssignment, 0, len(assignments))
	at := make(map[string]int, len(assignments))
	for _, a := range assignments {
		if a == nil || a.Role == nil || a.ID == "" || a.RoleID == "" {
			continue
		}
		if a.Role.Target == model.RoleTargetConditional {
			continue
		}
		if i, duplicate := at[a.RoleID]; duplicate {
			if a.ID < out[i].assignmentID {
				out[i].assignmentID = a.ID
			}
			continue
		}
		at[a.RoleID] = len(out)
		out = append(out, activeRoleAssignment{roleID: a.RoleID, assignmentID: a.ID})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].roleID != out[j].roleID {
			return out[i].roleID < out[j].roleID
		}
		return out[i].assignmentID < out[j].assignmentID
	})
	return out
}

// cloneActiveRoleAssignments は値を複製して返す。cache entry を読み出した側が
// 書き換えないようにする。
func cloneActiveRoleAssignments(in []activeRoleAssignment) []activeRoleAssignment {
	if in == nil {
		return nil
	}
	return append(make([]activeRoleAssignment, 0, len(in)), in...)
}

// GetUserAssigns returns the user's currently active role assignments.
// Mirrors upstream RoleService.getUserAssigns: expired assignments are
// filtered out (assignmentRepo.ListByUser already excludes rows whose
// expiresAt has passed). Used by admin/show-user to expose assignment
// metadata (createdAt / expiresAt / roleId) separately from the resolved
// role list returned by GetUserRoles.
func (s *Service) GetUserAssigns(userID string) ([]*model.RoleAssignment, error) {
	if userID == "" {
		return nil, nil
	}
	return s.assignmentRepo.ListByUser(userID)
}

// GetUserAssign returns the user's active assignment for one exact role.
func (s *Service) GetUserAssign(userID, roleID string, at time.Time) (*model.RoleAssignment, error) {
	if userID == "" || roleID == "" {
		return nil, nil
	}
	return s.assignmentRepo.FindActive(userID, roleID, at)
}

// evaluateConditionalRoles returns the subset of `target=conditional`
// roles whose `condFormula` evaluates to true for the user. Repository lookup
// failures are returned separately so checked policy consumers can fail closed;
// legacy callers may keep using the assigned-role fallback.
func (s *Service) evaluateConditionalRoles(userID string, assigned []*model.Role) ([]*model.Role, error) {
	allRoles, err := s.listRolesCached()
	if err != nil {
		return nil, fmt.Errorf("list roles for conditional evaluation: %w", err)
	}
	// 早期 short-circuit: conditional role が 1 つも無いなら user fetch を
	// 省略する (= upstream TS と同 optimization)。これで大多数のインスタンス
	// では DB round-trip が 1 回減る。
	if !hasConditionalRole(allRoles) {
		return nil, nil
	}
	if s.userRepo == nil {
		return nil, errors.New("conditional role user lookup is unavailable")
	}
	user, err := s.userRepo.FindByID(userID)
	if err != nil {
		return nil, fmt.Errorf("lookup user for conditional evaluation: %w", err)
	}
	if user == nil {
		return nil, errors.New("conditional role user lookup returned no user")
	}
	matched := make([]*model.Role, 0)
	for _, r := range allRoles {
		if r == nil || r.Target != model.RoleTargetConditional {
			continue
		}
		var formula CondFormula
		// CondFormula は datatypes.JSON。未設定だと "{}" が入っていて
		// type が空文字列のため EvalCond で false に倒れる。既存挙動と同じく
		// malformed JSON はこのロールだけ不一致として扱う。
		if err := json.Unmarshal(r.CondFormula, &formula); err != nil {
			continue
		}
		if EvalCond(user, assigned, formula, s.idGen) {
			matched = append(matched, r)
		}
	}
	return matched, nil
}

// isRootUser checks if the user is the root user.
//
//  1. meta.rootUserId と一致 (mk-go native パス)
//  2. user.isRoot=true (drop-in 互換、Misskey TS DB から引き継いだ場合の
//     fallback。userRepo が SetUserRepo で wire 済みのときのみ確認、#785)
//
// userRepo 未配線でも (1) のみで動作するので既存テスト互換性は保たれる。
func (s *Service) isRootUser(userID string) bool {
	root, _ := s.isRootUserChecked(userID)
	return root
}

// isRootUserChecked is isRootUser with an error when the answer false only
// means that the meta row or the user could not be read.
func (s *Service) isRootUserChecked(userID string) (bool, error) {
	// **`rootUserId` が設定されていれば、それが唯一の答え (#3037)。**
	//
	// 以前は「どちらかが一致すれば root」だったので、`user.isRoot` が立った
	// 利用者を**降ろす手段がどこにも無かった** — mk-go には `isRoot` を書く
	// 経路 (初回セットアップ) しか無く、admin API にも `false` に戻す口は
	// 無い。DB を直接触るしかないうえ、管理画面にも出ないので「元の運営者が
	// 永久に管理者のまま」という状態に気付けない。
	//
	// `rootUserId` を設定した時点で運営者は「root はこの利用者だ」と明示的に
	// 宣言しているので、そこに書かれていない `isRoot` は過去の遺物として
	// 無視してよい。
	//
	// **ただし `rootUserId` は `admin/update-meta` の保護列なので API からは
	// 書けない (#3037 レビューで実測)。** 現状の書き込みは初回セットアップの
	// 1 箇所だけで、引き継ぎには DB を直接触るしかない。この変更が与えるのは
	// 「`rootUserId` を書き換えられる手段を用意すれば剥奪も効く」という土台で
	// あって、剥奪の手段そのものではない。
	//
	// **未設定 (TS から引き継いだ DB) のときだけ `isRoot` に落ちる** ので、
	// #785 の drop-in 互換はそのまま。
	meta, metaErr := s.metaRepo.Fetch()
	if metaErr == nil && meta != nil && meta.RootUserID != nil && *meta.RootUserID != "" {
		return *meta.RootUserID == userID, nil
	}
	// **meta を読めないときは従来どおり `isRoot` を見る。** 「設定されて
	// いるか」が分からない状態で無視すると、DB の瞬断のあいだ本物の root が
	// 管理画面から締め出される。
	if s.userRepo != nil {
		u, err := s.userRepo.FindByID(userID)
		switch {
		case err == nil:
			if u != nil && u.IsRoot {
				return true, nil
			}
		case errors.Is(err, gorm.ErrRecordNotFound):
			// 削除済みユーザー / 不正な userID は root ではない、ログ不要。
		default:
			// 接続不良などの transient な障害は観測したい (admin path 限定で
			// 頻度が低いのでログコストは無視できる)。
			slog.Warn("role.isRootUser: userRepo.FindByID failed",
				"userID", userID, "err", err)
			return false, errors.Join(metaErr, err)
		}
	}
	return false, metaErr
}

// RolePrivileges reports the user's administrator / moderator status, and an
// error when it cannot be determined.
//
// **`IsAdministrator` / `IsModerator` は判定できないときに false を返す
// (#3037 レビュー)。** 「権限を持っているか」を知りたい大半の呼び出し側では
// それでよい (持っていない側に倒れる) が、**「相手が特権を持っていないことを
// 確かめてから触る」**判定では逆になる — `assignmentRepo.ListByUser` が一時的に
// 失敗する窓で、モデレーターが他の管理者のパスワードを発行できてしまう。
// そちらの用途はこの関数を使って error を 500 に倒すこと。
func (s *Service) RolePrivileges(userID string) (isAdministrator, isModerator bool, err error) {
	if s.isRootUser(userID) {
		return true, true, nil
	}
	roles, err := s.GetUserRoles(userID)
	if err != nil {
		return false, false, err
	}
	for _, r := range roles {
		if r.IsAdministrator {
			isAdministrator = true
		}
		if r.IsModerator || r.IsAdministrator {
			isModerator = true
		}
	}
	return isAdministrator, isModerator, nil
}

// IsAdministrator checks if the user has any administrator role or is root.
func (s *Service) IsAdministrator(userID string) bool {
	if s.isRootUser(userID) {
		return true
	}
	roles, err := s.GetUserRoles(userID)
	if err != nil {
		return false
	}
	for _, r := range roles {
		if r.IsAdministrator {
			return true
		}
	}
	return false
}

// IsPublicExplorable reports whether the role's timeline is publicly
// streamable: the role must be both isPublic and isExplorable. Used by the
// roleTimeline WS channel gate (#1549). Missing role or lookup error returns
// false (fail-closed). Backed by the cached role list, so no per-event DB query.
//
// 本家 2026.10.0 の role-timeline.ts は isPublic && isExplorable の両方を要求する
// (#17987)。isExplorable だけを見ると、非公開ロールの所属者の note がロール ID を
// 知っている人へ流れ、所属者が誰かを推測できてしまう。
func (s *Service) IsPublicExplorable(roleID string) bool {
	roles, err := s.listRolesCached()
	if err != nil {
		return false
	}
	for _, r := range roles {
		if r.ID == roleID {
			return r.IsPublic && r.IsExplorable
		}
	}
	return false
}

// HasPublicRoleTimeline reports whether any role has a timeline that can be
// streamed (IsPublicExplorable). It returns true when the roles cannot be read.
//
// 1 つも無ければ、ノートをロールのタイムラインへ配るために著者のロールを引かなくて
// よい (#4557)。IsPublicExplorable と同じロールの一覧を見るので、配る側と読む側の
// 判断がずれるのは、ロールの変更が他のプロセスへ伝わるまでの間だけ。
func (s *Service) HasPublicRoleTimeline() bool {
	roles, err := s.listRolesCached()
	if err != nil {
		return true
	}
	return slices.ContainsFunc(roles, func(r *model.Role) bool { return r != nil && r.IsPublic && r.IsExplorable })
}

// IsSilenced reports whether the user's merged role policies deny
// `canPublicNote`. Mirrors upstream Misskey where silencing is not a
// direct user flag but the outcome of a policy override on an assigned
// role. Users without any overriding role fall back to DefaultPolicies
// (canPublicNote=true) and are therefore not silenced.
func (s *Service) IsSilenced(userID string) bool {
	policies := s.GetUserPolicies(userID)
	if canPublic, ok := policies["canPublicNote"].(bool); ok {
		return !canPublic
	}
	return false
}

// BoolPolicyMayBeFalse reports whether the boolean policy key could resolve
// to something other than true for some user: the base policy (default and
// meta.policies) is not true, a role sets the key to a value other than true,
// or an effective-policy provider declares the key. It is conservative and
// returns true when the base policy or the roles cannot be read.
//
// Only meaningful for keys aggregated with OR (canPublicNote and the like):
// with every candidate true, the cascade cannot produce false.
//
// **利用者ごとの policy を引かずに「誰にも当たりえない」を判定するためのもの
// (#3369)。** リモートの投稿の取り込みは著者ごとに policy を引くと、利用者ごとの
// キャッシュに受信したノートの著者が際限なく積もる。ロールの一覧とベースの値は
// 利用者に依らないキャッシュから読む。
func (s *Service) BoolPolicyMayBeFalse(key string) bool {
	base := DefaultPoliciesClone()
	if err := s.applyMetaBasePolicies(base); err != nil {
		return true
	}
	if v, ok := base[key].(bool); !ok || !v {
		return true
	}
	for _, p := range s.snapshotPolicyProviders() {
		if slices.Contains(p.reg.Keys, key) {
			return true
		}
	}
	roles, err := s.listRolesCached()
	if err != nil {
		return true
	}
	for _, in := range s.newRolePolicyInputs(roles) {
		if o, ok := in.overrides[key]; ok && !o.UseDefault {
			if v, ok := o.Value.(bool); !ok || !v {
				return true
			}
		}
	}
	return false
}

// IsModerator checks if the user has any moderator/admin role or is root.
func (s *Service) IsModerator(userID string) bool {
	if s.isRootUser(userID) {
		return true
	}
	roles, err := s.GetUserRoles(userID)
	if err != nil {
		return false
	}
	for _, r := range roles {
		if r.IsModerator || r.IsAdministrator {
			return true
		}
	}
	return false
}

// IsModeratorChecked is IsModerator with an error when the privilege could not
// be determined, so that a caller can tell "not a moderator" from a failed read
// (#4681). It is never true together with an error.
func (s *Service) IsModeratorChecked(userID string) (bool, error) {
	return s.hasRoleFlagChecked(userID, func(r *model.Role) bool { return r.IsModerator || r.IsAdministrator })
}

// hasRoleFlagChecked reports whether the user is root or has a role matching
// flag. 条件つきロールを読めなかったときは、読めた分に当たらない限りエラーにする
// (GetUserRoles は条件つきロールの失敗を返さない)。
func (s *Service) hasRoleFlagChecked(userID string, flag func(*model.Role) bool) (bool, error) {
	root, rootErr := s.isRootUserChecked(userID)
	if root {
		return true, nil
	}
	snapshot, err := s.resolveUserRoleSnapshot(userID)
	if err != nil {
		return false, err
	}
	for _, r := range snapshot.roles {
		if flag(r) {
			return true, nil
		}
	}
	return false, errors.Join(rootErr, snapshot.conditionalErr)
}

// GetModerators returns the users that are moderators or administrators
// (including the root user) with non-expired role assignments. Mirrors
// upstream RoleService.getModerators(includeAdmins, includeRoot,
// excludeExpire). Used by the checkModeratorsActivity cron (#1563). Returns
// nil when userRepo is not wired (drop-in optional, #785).
//
// **条件つきロールのモデレーターは含まれない (#3037 レビュー 2 周目)。**
// 列挙するのは assignment 行だけなので、`GetUserRoles` 側ではモデレーターに
// なる利用者がここには出ない。**upstream も同じ** (`getModeratorIds` /
// `getAdministratorIds` が `roleAssignmentsRepository` だけを見る) ので
// parity として維持する。影響は通報の通知先とモデレーター不在の警告で、
// 権限の判定そのものには使われていない。
func (s *Service) GetModerators() ([]*model.User, error) {
	if s.userRepo == nil {
		return nil, nil
	}
	roles, err := s.listRolesCached()
	if err != nil {
		return nil, err
	}
	var roleIDs []string
	for _, r := range roles {
		if r.IsModerator || r.IsAdministrator {
			roleIDs = append(roleIDs, r.ID)
		}
	}
	idSet, err := s.activeAssignees(roleIDs)
	if err != nil {
		return nil, err
	}
	// includeRoot=true: meta.rootUserId を含める。
	if meta, err := s.metaRepo.Fetch(); err == nil && meta.RootUserID != nil && *meta.RootUserID != "" {
		idSet[*meta.RootUserID] = struct{}{}
	}
	if len(idSet) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	return s.userRepo.FindManyByIDs(ids)
}

// activeAssignees returns the ids of the users with a non-expired assignment
// of any of the roles, as a set the caller may add to.
func (s *Service) activeAssignees(roleIDs []string) (map[string]struct{}, error) {
	ids, err := s.assignmentRepo.ListActiveUserIDsByRoles(roleIDs)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(ids)+1)
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set, nil
}

// GetUsersWithPolicy returns the users who may perform an action gated by
// policyKey — the same set `HasRolePolicy` answers true for (#2987).
//
// 中身は root / 管理者 + **そのキーを true にする割り当て型ロールのメンバー**。
// `GetModerators` と同じ形で、ロールを走査して assignment を引く。
//
// **conditional role は列挙しない。** あちらは assignment を持たず、所属は
// 条件式で毎回計算されるので、列挙するには全ユーザー走査が要る。`GetModerators`
// も同じ制限を持つ (既存の割り切り) ので揃えてある。条件ロールでだけ権限を
// 与えられている人には通知が届かない。
//
// **base policy が true でも全員へは広げない。** `meta.policies` でそのキーを
// true にすると全利用者が `HasRolePolicy` を満たすが、それを宛先にすると
// 申請 1 件ごとに全員へ通知が飛ぶ。ここが答えるのは「運営チーム」= root /
// 管理者 + ロールで権限を与えられた人、に限る。
func (s *Service) GetUsersWithPolicy(policyKey string) ([]*model.User, error) {
	if s.userRepo == nil {
		return nil, nil
	}
	roles, err := s.listRolesCached()
	if err != nil {
		return nil, err
	}
	var roleIDs []string
	for _, r := range roles {
		// 管理者ロールは policy を見ずに通る (HasRolePolicy が短絡する)。
		// **モデレーターは短絡しない**ので、ここでも特別扱いしない。
		if r.IsAdministrator || s.roleMentionsPolicy(r, policyKey) {
			roleIDs = append(roleIDs, r.ID)
		}
	}
	idSet, err := s.activeAssignees(roleIDs)
	if err != nil {
		return nil, err
	}
	// root は常に通る (IsAdministrator が内部で root を含む)。
	if meta, err := s.metaRepo.Fetch(); err == nil && meta != nil && meta.RootUserID != nil && *meta.RootUserID != "" {
		idSet[*meta.RootUserID] = struct{}{}
	}
	if len(idSet) == 0 {
		return nil, nil
	}
	// **最終判定は HasRolePolicy に委ねる。** 上のループが集めるのは候補で、
	// 「そのキーに言及するロールのメンバー」でしかない。ここで許可の有無を
	// 自前で決めると `computePolicy` の cascade を再実装することになり、
	// **実際に割れていた** — priority 2 で false にするロールがあると
	// `computePolicy` はその群だけを集約するので priority 0 の許可は無視される
	// のに、素朴な「explicit に true か」判定では許可扱いになっていた。
	// 結果は「通知は届くのに審査 endpoint は 403」で、この機能が防ごうとした
	// 状態そのもの。
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		if !s.HasRolePolicy(id, policyKey) {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return s.userRepo.FindManyByIDs(ids)
}

// roleMentionsPolicy reports whether the role has an entry for policyKey at all.
//
// **値も priority も見ない。** ここは候補を集めるだけで、許可の有無は
// `HasRolePolicy` が決める。`useDefault` の entry も候補には入れる —
// 「高優先度でベース値を使う」宣言なので、cascade の結果を変えうる。
func (s *Service) roleMentionsPolicy(r *model.Role, policyKey string) bool {
	_, ok := s.policyOverrides.of(r)[policyKey]
	return ok
}

// HasRolePolicy reports whether `userID` is allowed to perform an action gated
// by `policyKey`. upstream `ApiCallService.ts` の requiredRolePolicy check と
// 等価な判定で、以下のいずれかなら true:
//
//  1. root user (= meta.rootUserId == userID or user.isRoot)
//  2. admin role assignment あり (IsAdministrator が内部で root も含む)
//  3. merged policies[policyKey] が bool true
//
// 未知 policyKey や非 bool 値が来ると false (= deny) に倒す。policy 配線忘れ
// による over-permissive な事故を避ける fail-closed 設計。
func (s *Service) HasRolePolicy(userID, policyKey string) bool {
	if s.IsAdministrator(userID) {
		return true
	}
	policies := s.GetUserPolicies(userID)
	v, ok := policies[policyKey]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

// HasRolePolicyChecked is HasRolePolicy with an error when the roles or the base
// policies could not be read (#4681). It is never true together with an error.
//
// プラグインの提供元の失敗と競合はエラーにしない。本体の結果に戻した値で答えるのは
// HasRolePolicy と同じで、エラーにすると、壊れたプラグインが直るまで呼び出し元が
// 失敗し続ける。
func (s *Service) HasRolePolicyChecked(userID, policyKey string) (bool, error) {
	admin, err := s.hasRoleFlagChecked(userID, func(r *model.Role) bool { return r.IsAdministrator })
	if admin || err != nil {
		return admin, err
	}
	policies, err := s.GetUserPoliciesCheckedForKeys(userID, policyKey)
	if err != nil && !errors.Is(err, ErrEffectivePolicyProvider) && !errors.Is(err, ErrEffectivePolicyReplacementConflict) {
		return false, err
	}
	b, ok := policies[policyKey].(bool)
	return ok && b, nil
}

// rolePolicyOverride mirrors the on-disk shape of one entry in
// `Role.policies`:
//
//	{ "<key>": { "useDefault": bool, "priority": 0|1|2, "value": any } }
type rolePolicyOverride struct {
	UseDefault bool `json:"useDefault"`
	Priority   int  `json:"priority"`
	Value      any  `json:"value"`
}

// parseRolePolicies decodes a role's `policies` jsonb column, skipping entries
// that do not have the expected `{useDefault, priority, value}` shape.
//
// key ごとに decode するのが要点。map 全体を 1 回で Unmarshal すると、
// 想定外の値が 1 つ混ざっただけでその role の override が丸ごと落ちる
// (「サイレンス用ロールを割り当てたのに効かない」等の silent failure)。
// upstream は JS の object lookup なので既知 policy 名だけを見ており、
// 余計なキーは何の影響も与えない。
func parseRolePolicies(raw []byte) map[string]rolePolicyOverride {
	if len(raw) == 0 {
		return nil
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make(map[string]rolePolicyOverride, len(entries))
	for key, val := range entries {
		var o rolePolicyOverride
		if err := json.Unmarshal(val, &o); err != nil {
			continue
		}
		out[key] = o
	}
	return out
}

// GetUserPolicies returns the user's effective role policies. The
// computation mirrors upstream Misskey TS `RoleService.getUserPolicies`
// so admin-authored policy overrides take effect identically (#1020):
//
//  1. Base policies = `DefaultPolicies()` merged with `meta.policies`
//     (admin が UI で設定する全 user 適用 base override)。
//  2. 各 policy key について、user の全 role (manual + conditional) から
//     その key の override を集める。entry が無い role は `useDefault=true,
//     priority=0` 扱い。
//  3. 最高 priority (2 → 1 → 0) のグループだけを aggregator で集約する:
//     - bool policies は `vs.some(v => v === true)` 相当 (OR)
//     - 数値 policies は `Math.max(...vs)` 相当
//     - `chatAvailability` は available > readonly > unavailable で優先集約
//  4. `useDefault=true` の override は base policies[name] を採用する。
//
// userID が "" の場合は base policies のみを返す (= upstream の userId==null
// と同等)。
// SetServerMaxFileSizeMb wires the server-wide upload size limit (MB) used to
// cap the aggregated maxFileSizeMb policy (upstream #17389)。0 で cap 無効。
func (s *Service) SetServerMaxFileSizeMb(mb int) { s.serverMaxFileSizeMb = mb }

// capServerMaxFileSize caps the maxFileSizeMb policy at serverMaxFileSizeMb,
// mirroring upstream `Math.min(serverMaxFileSizeMb, aggregated)` (#17389)。
// base-only / role 集約どちらの経路でも適用するため、全 return 直前で呼ぶ。
func (s *Service) capServerMaxFileSize(policies map[string]any) map[string]any {
	if s.serverMaxFileSizeMb <= 0 || policies == nil {
		return policies
	}
	if v, ok := policies["maxFileSizeMb"]; ok {
		// 本家は `Math.min(serverMaxFileSizeMb, Math.max(...vs))` なので、上限を
		// 超える値だけを下げ、0 以下はそのまま残す (drive 側で「保存できない」に
		// なる)。
		if policyAboveCap(v, s.serverMaxFileSizeMb) {
			policies["maxFileSizeMb"] = s.serverMaxFileSizeMb
		}
	}
	return policies
}

// capChunkedUpload caps the chunked upload policies (#2313) at the instance
// settings held in `meta`, in the same shape as capServerMaxFileSize. Without
// it an admin could grant a role enough concurrent sessions / pending bytes to
// fill object storage with incomplete multipart uploads.
//
// meta 由来なので startup 時の field ではなく都度 Fetch する (metaRepo は
// cached 実装が配線される)。Fetch 失敗時は cap せず素通しにする — ここで
// fail-closed に倒すと transient DB error で全 user の分割アップロードが
// 止まるが、cap 漏れの影響は「admin が設定した role 値がそのまま効く」に
// とどまるため。
func (s *Service) capChunkedUpload(policies map[string]any) map[string]any {
	if policies == nil || s.metaRepo == nil {
		return policies
	}
	meta, err := s.metaRepo.Fetch()
	if err != nil || meta == nil {
		return policies
	}
	capIntPolicy(policies, PolicyChunkedUploadMaxConcurrentSessions, meta.ChunkedUploadMaxSessionsPerUser)
	capIntPolicy(policies, PolicyChunkedUploadMaxPendingMb, meta.ChunkedUploadMaxPendingMbPerUser)
	return policies
}

// capIntPolicy clamps policies[key] to limit. limit <= 0 disables the cap,
// matching capServerMaxFileSize's "0 で cap 無効" convention.
func capIntPolicy(policies map[string]any, key string, limit int) {
	if limit <= 0 {
		return
	}
	v, ok := policies[key]
	if !ok {
		return
	}
	if policyUnlimitedOrAboveCap(v, limit) {
		policies[key] = limit
	}
}

// applyServerCaps applies every instance-level cap to the aggregated policies.
// GetUserPolicies の全 return 直前で呼ぶ。
func (s *Service) applyServerCaps(policies map[string]any) map[string]any {
	return s.capChunkedUpload(s.capServerMaxFileSize(policies))
}

// policyAboveCap reports whether a numeric policy exceeds a positive instance
// cap. Unlike policyUnlimitedOrAboveCap it leaves 0 and negative values alone,
// for policies where those mean "nothing allowed" rather than "unlimited".
func policyAboveCap(v any, limit int) bool {
	switch x := v.(type) {
	case int:
		return x > limit
	case int64:
		return x > int64(limit)
	case float64:
		return x > float64(limit)
	}
	return false
}

// policyUnlimitedOrAboveCap reports whether a numeric policy would disable a
// consumer's gate (<= 0) or exceed an authoritative positive instance cap.
// float64 is compared directly so a valid fractional maxFileSizeMb is not
// truncated to zero and accidentally replaced by a much larger cap.
func policyUnlimitedOrAboveCap(v any, limit int) bool {
	switch x := v.(type) {
	case int:
		return x <= 0 || x > limit
	case int64:
		return x <= 0 || x > int64(limit)
	case float64:
		return x <= 0 || x > float64(limit)
	}
	return false
}

func (s *Service) GetUserPolicies(userID string) map[string]any {
	// 解決は resolvePolicies に委譲する (provider 失敗時は errorless で
	// native-onlyの安全なmapを返す)。checked版はGetUserPoliciesCheckedがerrorを返す。
	out, _ := s.resolvePolicies(userID, nil, false)
	return out
}

// applyMetaBasePolicies overlays `meta.policies` (admin UI 設定の base
// override) onto the default policies map. Meta fetch and JSON errors are
// returned so checked consumers can fail closed instead of silently using
// permissive defaults. Unchecked consumers preserve the historical fail-soft
// behavior: defaults/native roles and registered providers are still resolved.
//
// JSON unmarshal は数値を float64 に倒すため、key が DefaultPolicies で int
// として宣言されている場合は明示的に int へ丸めて整合性を保つ (#1020 review:
// consumer 側の `policies[key].(int)` type assert が float64 で panic する
// regression を防ぐ)。base に無い未知 key は型情報が無いので素通し。
func (s *Service) applyMetaBasePolicies(base map[string]any) error {
	if s.metaRepo == nil {
		return nil
	}
	meta, err := s.metaRepo.Fetch()
	if err != nil {
		return err
	}
	if meta == nil || len(meta.Policies) == 0 {
		return nil
	}
	var metaPolicies map[string]any
	if err := json.Unmarshal(meta.Policies, &metaPolicies); err != nil {
		return err
	}
	for k, v := range metaPolicies {
		base[k] = coerceBasePolicy(k, base[k], v)
	}
	return nil
}

// fractionalPolicyKeys are int-typed base policies whose consumers accept a
// float64 (through PolicyNumber, or the rate limiter's own type switch), so a
// fractional value is kept as float64 instead of being truncated by
// coerceToBaseType (#3489).
//
// 切り捨てると 0.5 が 0 になり、drive の size policy では「保存できない」に
// 変わる (本家は 0.5MB まで通す)。role に付けた値は maxNumber が小数のまま
// 渡すので、consumer はもともと float64 を受けられる。他の int の key は
// `.(int)` で読む consumer があるので、今の丸めを保つ。集約 (aggregatePolicyValues)
// も同じ key だけ float64 の base を数値として扱う。
//
// rateLimitFactor も同じ (#4143)。本家の管理画面は 0.3 から 0.1 刻みで入れられ、
// 初回のウィザードも基本ロールに 0.3 や 1.25 のような小数を書く。切り捨てると 0.3 が
// 0 になり、0 は利用者ごとのレート制限を外す値なので、緩めたつもりの設定で制限
// そのものが消える。
var fractionalPolicyKeys = map[string]bool{
	"maxFileSizeMb":   true,
	"driveCapacityMb": true,
	"rateLimitFactor": true,
}

// coerceBasePolicy is coerceToBaseType that keeps finite fractional values of
// fractionalPolicyKeys.
func coerceBasePolicy(key string, base, override any) any {
	if f, ok := override.(float64); ok && fractionalPolicyKeys[key] &&
		!math.IsNaN(f) && !math.IsInf(f, 0) && f != math.Trunc(f) {
		return f
	}
	return coerceToBaseType(base, override)
}

// coerceToBaseType normalises a JSON-decoded value (typically float64 for
// numbers) into the base default's Go type so downstream consumers can
// type-assert safely. Only int / int64 / float64 numeric coercions are
// handled; bool / string / slice values pass through unchanged.
//
// NaN / +-Inf / overflow を伴う float64 は silently truncate せず base に
// 倒す (= 不正値 fail-soft)。Admin UI 経由で異常値が入っても overflow した
// 整数を consumer に渡さない安全策。
func coerceToBaseType(base, override any) any {
	switch base.(type) {
	case int:
		if i, ok := override.(int); ok {
			return i
		}
		if f, ok := override.(float64); ok {
			if !isFiniteAndInRange(f, math.MinInt, math.MaxInt) {
				return base
			}
			return int(f)
		}
	case int64:
		if i, ok := override.(int64); ok {
			return i
		}
		if i, ok := override.(int); ok {
			return int64(i)
		}
		if f, ok := override.(float64); ok {
			if !isFiniteAndInRange(f, math.MinInt64, math.MaxInt64) {
				return base
			}
			return int64(f)
		}
	case float64:
		if f, ok := override.(float64); ok {
			// float64 base はそのまま受ける (DefaultPolicies に該当する base 型
			// は現状存在しないが、将来 float64 policy が追加されたとき NaN/Inf
			// が consumer に漏れないよう guard する)。
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return base
			}
			return f
		}
		if i, ok := override.(int); ok {
			return float64(i)
		}
	case []string:
		// uploadableFileTypes 等の slice 型 policy。JSON unmarshal は
		// `[]any` で返すので `[]string` に coerce する (#1034 follow-up:
		// aggregator の `case []string` 経路を bypass しないために必要)。
		// trim + 空文字 skip は normalizeStringSlice に委譲して role 内で
		// 一貫させる。
		if s, ok := override.([]string); ok {
			return s
		}
		// **空の一覧は空の一覧として採る。** uploadableFileTypes を空にするのは、
		// 本家では「何も上げさせない」の意味になる。以前は normalize して 0 件
		// なら base に戻していたので、欄を空にして保存しても既定の許可に戻った。
		// base に倒すのは型不一致 (object / bool / null。normalizeStringSlice が
		// nil を返す) のときだけにする。
		if normalized := normalizeStringSlice(override); normalized != nil {
			return normalized
		}
		return base
	}
	return override
}

// isFiniteAndInRange returns true when v is a finite float64 that can be
// truncated to an int / int64 without overflow. lo / hi are taken as float64
// so callers can use untyped consts like `math.MinInt` / `math.MaxInt`
// (their underlying type is `int`, which is platform-dependent — taking
// float64 here keeps the helper portable on 32-bit builds).
//
// 上限は `<` で厳密比較する。`float64(math.MaxInt64)` は IEEE 754 で表現
// できず `2^63` に丸まるため、`v == 2^63` で受け入れると `int64(v)` の
// 結果が implementation-defined になる。`v < hi` でその境界を弾く。
// 下限の `>= lo` は `math.MinInt*` (= -2^N) が float64 で exactly 表現
// できるので等号を許容して OK。
func isFiniteAndInRange(v, lo, hi float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	return v >= lo && v < hi
}

// policyEntry pairs a role's effective value for a given policy key with
// its declared priority (0/1/2). Used internally by computePolicy.
type policyEntry struct {
	priority int
	value    any
	// explicit reports whether a role (or provider) actually set a value for
	// this key, as opposed to falling back to the base default.
	//
	// **intersection で集約する policy にだけ意味がある (#2898)。** 未設定の
	// ロールには base (opt-out なら空の一覧) が積まれるので、素直に
	// intersection を取ると 1 つでも未設定のロールがあれば必ず空になり、
	// 設定したロールの値が消える。GetUserRoles は conditional role も含むので、
	// 管理者が割り当てていない自動マッチのロール 1 つで効かなくなっていた。
	explicit bool
}

// rolePolicyInput は 1 つのロールが集約へ渡すものの全体:
//
//   - roleID: どのロールか（置換の対象を突き合わせるため）
//   - overrides: `Role.Policies` を key ごとに decode した結果
//   - replacements: provider がこの要求で「native contribution の代わりに使う」と
//     宣言した entry（key ごと）。provider が置換しなかったロールは nil。
//
// **aggregator は一切知らない。** entry を 1 つ選んで priority cascade に積むだけなので、
// 置換の有無は関数内で完結する。
type rolePolicyInput struct {
	roleID    string
	overrides map[string]rolePolicyOverride
	// replacements はこのロールの置換 entry。provider が置換しなかったロールでは
	// nil のまま（= native entry が使われる）。
	replacements map[string]policyEntry
}

// entry は、このロールが key に対して寄与する entry を返す。置換されていれば置換 entry
// （**元 native entry の priority を引き継ぐ**）、されていなければ native entry。
func (in rolePolicyInput) entry(key string, baseVal any) policyEntry {
	if replacement, ok := in.replacements[key]; ok {
		return replacement
	}
	return rolePolicyEntry(in.overrides, key, baseVal)
}

// rolePolicyEntry は置換されていないロールが key に寄与する entry。**この role が key を
// 宣言していない場合は base 値を priority 0 で参加させる**という upstream 互換の既定が
// ここに入る。
func rolePolicyEntry(overrides map[string]rolePolicyOverride, key string, baseVal any) policyEntry {
	p, ok := overrides[key]
	if !ok {
		return policyEntry{priority: 0, value: baseVal}
	}
	if p.UseDefault {
		return policyEntry{priority: p.Priority, value: baseVal}
	}
	return policyEntry{priority: p.Priority, value: p.Value, explicit: true}
}

// newRolePolicyInputs は解決したロールを「ロールIDつきで集約できる」形へ変換する。
// `Role.Policies` が空 / パース不能なロールは overrides が nil のまま入り、集約では
// base 参加 = 従来と同じ。
func (s *Service) newRolePolicyInputs(roles []*model.Role) []rolePolicyInput {
	out := make([]rolePolicyInput, 0, len(roles))
	for _, r := range roles {
		if r == nil {
			out = append(out, rolePolicyInput{})
			continue
		}
		out = append(out, rolePolicyInput{roleID: r.ID, overrides: s.policyOverrides.of(r)})
	}
	return out
}

// computePolicy resolves the effective value for a single policy key by
// applying upstream TS priority cascade + per-key aggregator. baseVal is the
// merged default+meta value used when a role specifies useDefault=true or when
// no role has an override. inputs carries each role's parsed policies plus the
// replacement entries an effective-policy provider supplied for it. extra
// carries effective-policy provider contributions for the key (already validated
// & type-checked by the host); it is merged into the same priority cascade as the
// role overrides.
func computePolicy(key string, baseVal any, inputs []rolePolicyInput, extra []policyEntry) any {
	// 各 role がこの policy に寄与する entry を組み立てる。entry 無し = priority=0,
	// useDefault=true (= base にフォールバック) として扱う。
	collected := make([]policyEntry, 0, len(inputs)+len(extra))
	for _, in := range inputs {
		collected = append(collected, in.entry(key, baseVal))
	}
	// provider contribution は同じ priority cascade に参加させる (= native と provider は
	// 同一 priority グループ内で aggregate される)。
	collected = append(collected, extra...)
	// upstream: priority 2 → 1 → 0 の順で「該当 priority に少なくとも 1 件
	// あればそのグループだけ aggregate」。fallback の priority 0 は全 role
	// を対象とする (= entry が無い role の priority=0 default も含めて集約)。
	//
	// **intersection の policy は明示設定した entry だけを集約する (#2898)。**
	// 詳細は policyEntry.explicit のコメント。
	onlyExplicit := aggregatesByIntersection(key)
	for _, prio := range []int{2, 1} {
		// **グループの有無は explicit を見ずに判定する (#2898)。** 絞った結果で
		// 判定すると `useDefault=true, priority=2` (= このロールは高優先度で
		// ベース値を使う) だけの層で group が空になり、cascade が priority 0 まで
		// 滑り落ちる。intersection の policy でだけ upstream の cascade
		// (「priority 2 に 1 件でもあればそのグループだけ集約」) が崩れる。
		if !hasPriority(collected, prio) {
			continue
		}
		return aggregatePolicyValues(key, baseVal, filterByPriority(collected, prio, onlyExplicit))
	}
	// priority=0 fallback: 全 entry を対象に集約する (= 各 role が default
	// fallback でも、複数 role の数値 max / bool OR が反映される)。
	values := make([]any, 0, len(collected))
	for _, e := range collected {
		if onlyExplicit && !e.explicit {
			continue
		}
		values = append(values, e.value)
	}
	return aggregatePolicyValues(key, baseVal, values)
}

// hasPriority reports whether any entry declares the given priority,
// regardless of whether it set an explicit value.
func hasPriority(entries []policyEntry, prio int) bool {
	for _, e := range entries {
		if e.priority == prio {
			return true
		}
	}
	return false
}

func filterByPriority(entries []policyEntry, prio int, onlyExplicit bool) []any {
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		if e.priority != prio {
			continue
		}
		if onlyExplicit && !e.explicit {
			continue
		}
		out = append(out, e.value)
	}
	return out
}

// aggregatesByIntersection reports whether a policy key is merged by set
// intersection instead of the default aggregator for its type.
//
// **1 箇所で判定する (#2898)。** computePolicy (どの entry を集約に渡すか) と
// aggregatePolicyValues (どう畳むか) の両方が同じ答えを必要とするので、
// 別々に key 名を書くと片方だけ直す形の穴ができる。
func aggregatesByIntersection(key string) bool {
	return key == PolicyOptOutNotificationTypes
}

// aggregatePolicyValues applies the per-key aggregator (bool OR / numeric
// max / chatAvailability ranked / []string set union) to the supplied
// candidate values. The fallback for unrecognized shapes is the baseVal
// so unknown policies behave like "useDefault for every role".
//
// Only the types actually present in `DefaultPolicies()` are wired here:
// bool, int, string (chatAvailability), []string (uploadableFileTypes), plus
// float64 for the fractionalPolicyKeys whose base may be fractional (#3489)。
// 新規 policy 追加で int64 / 他の type が必要になったら分岐を追加。
func aggregatePolicyValues(key string, baseVal any, values []any) any {
	if len(values) == 0 {
		return baseVal
	}
	switch baseVal.(type) {
	case bool:
		for _, v := range values {
			if b, ok := v.(bool); ok && b {
				return true
			}
		}
		return false
	case int:
		return maxNumber(values, baseVal)
	case float64:
		// 基本ポリシーの小数を残す key (coerceBasePolicy) は、base が float64 に
		// なっても int と同じく role の値の最大を取る。他の key で float64 の
		// base は来ない想定なので、従来どおり base を返す。
		if fractionalPolicyKeys[key] {
			return maxNumber(values, baseVal)
		}
		return baseVal
	case string:
		if key == "chatAvailability" {
			return aggregateChatAvailability(values)
		}
		return baseVal
	case []string:
		if aggregatesByIntersection(key) {
			// **union ではなく intersection (#2898)。** これは「受け取らない」
			// 一覧なので、union にすると複数ロールに属するほど通知が減る =
			// 厳しい方に倒れる。upstream の policy は緩い方に倒す (bool は OR、
			// 数値は max) ので、全ロールが切っている型だけを切る。
			return aggregateStringSetIntersection(values, baseVal)
		}
		// upstream RoleService.calc('uploadableFileTypes', set union) と等価。
		// 全 role の値を flatten + trim + 空文字 skip した set union を deterministic
		// に sort して返す。各 entry は []string (DefaultPolicies) または []any
		// (JSON unmarshal 経由) のどちらでも accept する (#1034)。
		return aggregateStringSetUnion(values, baseVal)
	default:
		return baseVal
	}
}

// aggregateStringSetUnion merges the supplied candidate values into a
// deterministic []string by set union. Each candidate may be []string
// (DefaultPolicies / Go literal) or []any (JSON unmarshal 由来)。trim +
// 空文字 skip で upstream Misskey TS `RoleService.calc` の per-entry trim と
// 一致させる。
//
// **空の一覧も候補として数える。** 本家の calc は空の配列もそのまま和集合に
// 入れるので、全候補が空なら結果は空 (uploadableFileTypes なら全部拒否) になる。
// baseVal に戻すのは、型の合う候補が 1 つも無い (全部が型不一致か型付きの
// nil) ときだけ。以前は和集合が 0 件なら baseVal に戻していたので、管理者が
// 空にした一覧が既定の許可に化けていた。
func aggregateStringSetUnion(values []any, baseVal any) any {
	set := make(map[string]struct{})
	valid := false
	for _, v := range values {
		norm := normalizeStringSlice(v)
		if norm == nil {
			continue
		}
		valid = true
		for _, s := range norm {
			set[s] = struct{}{}
		}
	}
	if !valid {
		return baseVal
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// aggregateStringSetIntersection merges the supplied candidate values by set
// intersection, returning a deterministic []string.
//
// **optOutNotificationTypes 専用 (#2898)。** 「受け取らない」一覧なので、
// set union だと複数ロールに属するほど通知が減る = 厳しい方に倒れる。
// 全ロールが切っている型だけを切ることで、upstream の policy 集約 (bool は OR、
// 数値は max) と同じ「緩い方に倒す」向きに揃う。
//
// **型不一致の候補は無視する。** normalizeStringSlice は型不一致に nil を、
// 「slice だが 0 件」に非 nil の空 slice を返す。前者を intersection に
// 参加させると結果が必ず空になり、不正な値を持つ role が 1 つあるだけで
// 他 role の設定が消える。後者は「何も切らない」の明示なので参加させる
// (結果は空 = 何も切らない)。
//
// 有効な候補が 1 つも無ければ baseVal をそのまま返す (union と同じ fail-soft)。
func aggregateStringSetIntersection(values []any, baseVal any) any {
	var acc map[string]struct{}
	for _, v := range values {
		norm := normalizeStringSlice(v)
		if norm == nil {
			continue
		}
		cur := make(map[string]struct{}, len(norm))
		for _, s := range norm {
			cur[s] = struct{}{}
		}
		if acc == nil {
			acc = cur
			continue
		}
		for k := range acc {
			if _, ok := cur[k]; !ok {
				delete(acc, k)
			}
		}
	}
	if acc == nil {
		return baseVal
	}
	out := make([]string, 0, len(acc))
	for s := range acc {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// normalizeStringSlice coerces a JSON-decoded or Go literal slice into a
// []string, trimming whitespace and skipping empty entries. Accepts
// []string / []any / nil。型不一致は nil で返す (= caller 側で fail-soft)。
//
// 戻り値の semantics:
//   - 型不一致 (string / int / map など slice 以外) と型付きの nil
//     ([]string(nil) / []any(nil)) → nil
//   - nil でない slice で 0 件入力 / 全 entry が空文字 / 型不一致 → 非 nil の空
//     slice ([]string{})
//
// caller は「使える entry の有無」を見るときは `len(...) > 0` で判定する
// (`!= nil` だと 0 件の空 slice も「あり」扱いになる)。
//
// drive package の normalizeMimePatterns と同等の logic だが、role 側で
// 集約に使うため独立 helper を持つ (パッケージ境界を越えるより少量の
// duplicate を許容)。
func normalizeStringSlice(raw any) []string {
	switch v := raw.(type) {
	case nil:
		return nil
	case []string:
		// 型付きの nil (プラグインが「何も言わない」で返す []string(nil)) は
		// 未設定として扱う。明示的な空の一覧は nil でない []string{} だけ。
		if v == nil {
			return nil
		}
		out := make([]string, 0, len(v))
		for _, s := range v {
			s = strings.TrimSpace(s)
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		if v == nil {
			return nil
		}
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	default:
		return nil
	}
}

// maxNumber picks the maximum host-int-compatible number without converting
// typed integers through float64. Fractional float64 values remain supported
// for native role policies such as sub-megabyte maxFileSizeMb values.
func maxNumber(values []any, base any) any {
	var best intBaseNumeric
	found := false
	for _, v := range values {
		candidate, ok := intBaseNumber(v)
		if !ok {
			continue
		}
		if !found || candidate.greaterThan(best) {
			best = candidate
			found = true
		}
	}
	if !found {
		return base
	}
	return best.normalized
}

type intBaseNumeric struct {
	integer    bool
	intValue   int64
	floatValue float64
	normalized any
}

func intBaseNumber(value any) (intBaseNumeric, bool) {
	switch v := value.(type) {
	case int:
		return intBaseNumeric{integer: true, intValue: int64(v), normalized: v}, true
	case int64:
		converted := int(v)
		if int64(converted) != v {
			return intBaseNumeric{}, false
		}
		return intBaseNumeric{integer: true, intValue: v, normalized: converted}, true
	case float64:
		converted, ok := safelyConvertFloatToHostInt(v)
		if !ok {
			return intBaseNumeric{}, false
		}
		if v == math.Trunc(v) {
			return intBaseNumeric{integer: true, intValue: int64(converted), normalized: converted}, true
		}
		return intBaseNumeric{floatValue: v, normalized: v}, true
	default:
		return intBaseNumeric{}, false
	}
}

func (n intBaseNumeric) greaterThan(other intBaseNumeric) bool {
	if n.integer && other.integer {
		return n.intValue > other.intValue
	}
	if !n.integer && !other.integer {
		return n.floatValue > other.floatValue
	}
	if n.integer {
		return compareIntToFraction(n.intValue, other.floatValue) > 0
	}
	return compareIntToFraction(other.intValue, n.floatValue) < 0
}

// compareIntToFraction compares exact i with finite, in-range, non-integral f.
// Converting f's truncated integer part is safe and avoids converting i to a
// potentially lossy float64.
func compareIntToFraction(i int64, f float64) int {
	truncated := int64(f)
	if f > 0 {
		if i <= truncated {
			return -1
		}
		return 1
	}
	if i < truncated {
		return -1
	}
	return 1
}

// safelyConvertFloatToHostInt checks the host-int half-open range before the
// conversion. The positive bound is exclusive because float64(MaxInt64)
// rounds to 2^63, while the exact MaxInt32 remains safely below 2^31.
func safelyConvertFloatToHostInt(v float64) (int, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	min := float64(math.MinInt)
	maxExclusive := -min
	if v < min || v >= maxExclusive {
		return 0, false
	}
	return int(v), true
}

// aggregateChatAvailability picks the most permissive value among
// {available, readonly, unavailable}, mirroring upstream TS. When the
// supplied values contain a typed entry, that one wins over fallback to
// the base default — the function always returns one of the three literal
// strings ("available" / "readonly" / "unavailable").
func aggregateChatAvailability(values []any) any {
	hasReadonly := false
	for _, v := range values {
		if s, ok := v.(string); ok {
			switch s {
			case "available":
				return "available"
			case "readonly":
				hasReadonly = true
			}
		}
	}
	if hasReadonly {
		return "readonly"
	}
	return "unavailable"
}

// Assign assigns a role to a user with an optional expiration.
func (s *Service) Assign(userID, roleID string, expiresAt *time.Time) error {
	assignedRole, err := s.findRoleByID(roleID)
	if err != nil {
		return err
	}
	exists, err := s.assignmentRepo.Exists(userID, roleID)
	if err != nil {
		return err
	}
	if exists {
		return ErrAlreadyAssigned
	}
	// 期限の切れた割り当ての行は、日次の掃除まで残る。残したまま作ると
	// (userId, roleId) の一意制約に当たるので、本家と同じく先に消す。
	if err := s.assignmentRepo.DeleteExpiredOf(userID, roleID, time.Now()); err != nil {
		return err
	}
	a := &model.RoleAssignment{
		ID:        s.idGen.Generate(time.Now()),
		UserID:    userID,
		RoleID:    roleID,
		ExpiresAt: expiresAt,
	}
	if err := s.assignmentRepo.Create(a); err != nil {
		return err
	}
	// upstream RoleService.assign は role.lastUsedAt を更新する (#2061)。eval は
	// lastUsedAt を使わないので rolesListCache の invalidate は不要 (admin/roles/list は
	// ListByLastUsed で fresh に引く)。失敗しても割当自体は成功扱いで続行する。
	if err := s.roleRepo.UpdateFields(roleID, map[string]any{"lastUsedAt": time.Now()}); err != nil {
		slog.Warn("role assign: lastUsedAt update failed", "role", roleID, "err", err)
	}
	s.invalidateUserPolicyCaches(userID)
	// public role の割当のみ通知する (upstream RoleService.assign の
	// `if (role.isPublic && user.host === null)`)。local 判定は notifier 側の
	// notifyLocalUser が host==nil で担保するので、ここでは isPublic だけ見る。
	if assignedRole != nil && assignedRole.IsPublic && s.roleAssignNotifier != nil {
		s.roleAssignNotifier.OnRoleAssigned(userID, roleID)
	}
	return nil
}

func (s *Service) findRoleByID(id string) (*model.Role, error) {
	if id == "" {
		return nil, ErrRoleNotFound
	}
	role, err := s.roleRepo.FindByID(id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrRoleNotFound
		}
		return nil, err
	}
	return role, nil
}

// Unassign removes a role from a user.
func (s *Service) Unassign(userID, roleID string) error {
	exists, err := s.assignmentRepo.Exists(userID, roleID)
	if err != nil {
		return err
	}
	if !exists {
		// 本家と同じく、期限の切れた行が残っていれば消したうえで「割り当て無し」にする。
		if err := s.assignmentRepo.DeleteExpiredOf(userID, roleID, time.Now()); err != nil {
			return err
		}
		return ErrNotAssigned
	}
	if err := s.assignmentRepo.Delete(userID, roleID); err != nil {
		return err
	}
	// upstream RoleService.unassign も role.lastUsedAt を更新する (#2061)。
	if err := s.roleRepo.UpdateFields(roleID, map[string]any{"lastUsedAt": time.Now()}); err != nil {
		slog.Warn("role unassign: lastUsedAt update failed", "role", roleID, "err", err)
	}
	s.invalidateUserPolicyCaches(userID)
	return nil
}

// Create creates a new role.
func (s *Service) Create(name, description string, opts CreateOptions) (*model.Role, error) {
	now := time.Now()
	target := model.RoleTargetManual
	if opts.Target == model.RoleTargetConditional {
		target = model.RoleTargetConditional
	}
	role := &model.Role{
		ID:                              s.idGen.Generate(now),
		UpdatedAt:                       now,
		LastUsedAt:                      now,
		Name:                            name,
		Description:                     description,
		Color:                           opts.Color,
		IconURL:                         opts.IconURL,
		IsModerator:                     opts.IsModerator,
		IsAdministrator:                 opts.IsAdministrator,
		IsPublic:                        opts.IsPublic,
		AsBadge:                         opts.AsBadge,
		IsExplorable:                    opts.IsExplorable,
		Target:                          target,
		DisplayOrder:                    opts.DisplayOrder,
		CanEditMembersByModerator:       opts.CanEditMembersByModerator,
		PreserveAssignmentOnMoveAccount: opts.PreserveAssignmentOnMoveAccount,
	}
	if len(opts.CondFormula) > 0 {
		role.CondFormula = opts.CondFormula
	}
	if len(opts.Policies) > 0 {
		role.Policies = opts.Policies
	}
	// **`policies` を入れたあとに判定する。** 手前に置くと `role.Policies` が
	// まだ空なので、policy 経由の自己付与を素通りさせる (#3037 レビュー)。
	if err := checkConditionalPrivilege(target, role.CondFormula, role.Policies, opts.IsModerator, opts.IsAdministrator); err != nil {
		return nil, err
	}
	if err := s.roleRepo.Create(role); err != nil {
		return nil, err
	}
	// 新規 role 追加時は条件分岐せず常に全 cache を flush する。理由:
	//  (a) conditional role の場合は condFormula 評価で全 user の userRole
	//      Cache に影響が出る (= 既存 user が新規 role に hit するかも)。
	//  (b) opts から「conditional or not」を判別して flush 範囲を絞ることも
	//      可能だが、admin role 作成は超低頻度 (~週 1) なので最適化価値が低い。
	s.invalidateRolePolicyCaches(role.ID)
	return role, nil
}

// CreateOptions holds optional parameters for role creation.
//
// Color / IconURL は upstream paramDef で nullable; nil ポインタはそのまま
// 「設定なし」を意味する。CondFormula / Policies は upstream JSON object で、
// nil / 空なら model のデフォルト ("{}") が使われる。
type CreateOptions struct {
	Color                           *string
	IconURL                         *string
	Target                          model.RoleTarget
	CondFormula                     datatypes.JSON
	IsModerator                     bool
	IsAdministrator                 bool
	IsPublic                        bool
	AsBadge                         bool
	IsExplorable                    bool
	DisplayOrder                    int
	Policies                        datatypes.JSON
	CanEditMembersByModerator       bool
	PreserveAssignmentOnMoveAccount bool
}

// Show returns a role by ID.
func (s *Service) Show(id string) (*model.Role, error) {
	return s.findRoleByID(id)
}

// List returns all roles.
func (s *Service) List() ([]*model.Role, error) {
	return s.roleRepo.List()
}

// ListByLastUsed returns roles ordered by lastUsedAt DESC for admin/roles/list
// (upstream `order: { lastUsedAt: 'DESC' }`、#2061)。eval 用の cache を経由せず
// 毎回 fresh で引くので、Assign/Unassign の lastUsedAt 更新が即反映される。
func (s *Service) ListByLastUsed() ([]*model.Role, error) {
	return s.roleRepo.ListByLastUsed()
}

// ExistingRoleIDSet returns the set of all current role ids. get-avatar-
// decorations / get-emoji 系が削除済ロール ID を除去するために使う (#1543)。
func (s *Service) ExistingRoleIDSet() (map[string]bool, error) {
	roles, err := s.roleRepo.List()
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(roles))
	for _, r := range roles {
		set[r.ID] = true
	}
	return set, nil
}

// PublicRoleIDSet returns the set of current role ids whose isPublic is true.
// get-avatar-decorations が未ログインの呼び出し元へ返すロール ID を絞るために使う。
//
// 本家 2026.10.0 の get-avatar-decorations.ts は、未ログインには isPublic な
// ロールの ID だけを返す (#17987)。非公開ロールの ID を匿名で列挙できると、
// そのロールの存在と ID が外へ漏れる。
func (s *Service) PublicRoleIDSet() (map[string]bool, error) {
	roles, err := s.roleRepo.List()
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(roles))
	for _, r := range roles {
		if r.IsPublic {
			set[r.ID] = true
		}
	}
	return set, nil
}

// FilterExistingRoleIDs returns the subset of ids that exist in `existing`,
// preserving input order. 戻り値は常に非 nil (空でも []) なので JSON では null
// ではなく [] になる。upstream get-avatar-decorations.ts は roleIds を現存ロール
// で filter して削除済ロール ID を除去する (#1543)。
func FilterExistingRoleIDs(ids []string, existing map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if existing[id] {
			out = append(out, id)
		}
	}
	return out
}

// ListByRole returns role assignments (with User preloaded) for the given
// role, paginated by untilID/sinceID (assignment.id keyset). Misskey TS の
// admin/roles/users 互換 envelope ({id, createdAt, user}) を組み立てるため
// User だけでなく RoleAssignment 自体を返す。
func (s *Service) ListByRole(roleID, untilID, sinceID string, limit int) ([]*model.RoleAssignment, error) {
	if _, err := s.findRoleByID(roleID); err != nil {
		return nil, err
	}
	return s.assignmentRepo.ListByRole(roleID, untilID, sinceID, limit)
}

// ListVisibleByRole is ListByRole restricted to the assignees non-moderators
// may see (not suspended, not a deleted local user). roles/users uses it for
// non-moderator viewers (#3999).
func (s *Service) ListVisibleByRole(roleID, untilID, sinceID string, limit int) ([]*model.RoleAssignment, error) {
	if _, err := s.findRoleByID(roleID); err != nil {
		return nil, err
	}
	return s.assignmentRepo.ListVisibleByRole(roleID, untilID, sinceID, limit)
}

// CountAssignedUsers returns the number of users currently assigned to a role
// (non-expired assignments). Used by the Role packer's usersCount field. On
// repository error it returns 0 so packing never fails the whole response.
func (s *Service) CountAssignedUsers(roleID string) int {
	n, err := s.assignmentRepo.CountActiveByRole(roleID)
	if err != nil {
		// fail-soft: pack 全体を失敗させない (upstream は 500 だが mk-go は
		// best-effort で 0 を返す)。ただし silent に 0 を返すと corrupt/transient
		// DB error が usersCount:0 として隠れるため warn で観測可能にする。
		slog.Warn("role: CountActiveByRole failed; usersCount falls back to 0", "roleId", roleID, "err", err)
		return 0
	}
	return n
}

// CountVisibleAssignedUsers is CountAssignedUsers restricted to the assignees
// ListVisibleByRole returns, so the usersCount a non-moderator sees matches
// the members roles/users shows them (#3999). Errors fall back to 0 like
// CountAssignedUsers.
func (s *Service) CountVisibleAssignedUsers(roleID string) int {
	n, err := s.CountVisibleAssignedUsersErr(roleID)
	if err != nil {
		slog.Warn("role: CountVisibleByRole failed; usersCount falls back to 0", "roleId", roleID, "err", err)
	}
	return n
}

// CountVisibleAssignedUsersErr is CountVisibleAssignedUsers that returns the
// repository error instead of logging it, for callers that must not cache a
// fallback 0 and log it themselves (#4263). On error it returns 0.
func (s *Service) CountVisibleAssignedUsersErr(roleID string) (int, error) {
	n, err := s.assignmentRepo.CountVisibleByRole(roleID)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// UpdateFields updates the named columns of an existing role and
// returns the role state after the update for audit logging. Returns
// ErrRoleNotFound if the role does not exist before the update.
//
// Misskey TS counterpart: admin/roles/update mutates the role then
// reads it back to render before/after diffs. We mirror that flow so
// the moderation log can include both snapshots.
func (s *Service) UpdateFields(id string, fields map[string]any) (*model.Role, error) {
	current, err := s.findRoleByID(id)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		// **読み直す。** 既存テストが「更新後の姿を返す」契約として
		// 2 回目の lookup を固定している (readback の失敗を潰さないため)。
		return s.findRoleByID(id)
	}
	// **更新後の姿で判定する (#3037)。** 「条件つきに変える」「管理者を
	// 立てる」「条件を差し替える」のどれか 1 つだけを送っても自己付与可能な
	// 組み合わせは作れるので、既存の値に重ねてから見る。
	if err := checkConditionalPrivilege(mergedRoleShape(current, fields)); err != nil {
		return nil, err
	}
	if err := s.roleRepo.UpdateFields(id, fields); err != nil {
		return nil, err
	}
	// role の field 変更は (a) conditional role の評価結果に直結
	// (target / condFormula) または (b) 既に role assigned の user の policy
	// 結果に直結 (policies / isModerator / isAdministrator) する。前者は
	// rolesListCache のみで十分だが後者は per-user userRoleCache も flush
	// しないと最大 5min stale な policy が返り続け、admin の意図と乖離して
	// 「policy 反映されない」となる (PR #1102 で塞ぐ user 報告経路)。
	// admin 経由 update は頻度が低いので、field 差分判定せず常に全 cache を
	// flush する保守的選択を取る。
	s.invalidateRolePolicyCaches(id)
	return s.findRoleByID(id)
}

// privilegedPolicyKeys are the role policies that gate `/admin/*` endpoints.
//
// **`isAdministrator` / `isModerator` だけでは足りない (#3037 レビュー)。**
// これらの policy は `RequireRolePolicy` だけで admin の endpoint を開ける
// (`admin/emoji/*` は 20 route、`admin/avatar-decorations/*` は 4 route で、
// どちらも `RequireModerator` を併用していない)。つまり
// `{"target":"conditional","condFormula":{"type":"isCat"},
//
//	"policies":{"canManageCustomEmojis":{"value":true}}}`
//
// は「猫と名乗るだけでインスタンス全体の絵文字を消せるロール」になる。
// **管理者フラグを塞いだことで「システムが守ってくれる」と読まれるぶん、
// こちらが無警告で通るのはより悪い。**
//
// 一覧は `internal/entitycompat` の gate が router と突き合わせるので、
// admin を policy だけで開ける endpoint を足したらここも増える。
var privilegedPolicyKeys = map[string]struct{}{
	"canManageCustomEmojis":      {},
	"canManageAvatarDecorations": {},
}

// grantsPrivilegedPolicy reports whether the role's `policies` hand out one of
// privilegedPolicyKeys with a true value.
//
// **`useDefault` の entry と false は数えない。** 既定へ戻す / 明示的に
// 与えない設定まで弾くと、正当なロールが作れなくなる。
func grantsPrivilegedPolicy(policies []byte) bool {
	if len(policies) == 0 {
		return false
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(policies, &entries); err != nil {
		// **読めない policies は判定できない。** 条件つき + 読めない、の
		// 組み合わせは拒否側へ倒す (condFormula と同じ扱い)。
		return true
	}
	for key, raw := range entries {
		if _, ok := privilegedPolicyKeys[key]; !ok {
			continue
		}
		var o rolePolicyOverride
		if err := json.Unmarshal(raw, &o); err != nil {
			return true
		}
		if o.UseDefault {
			continue
		}
		if v, ok := o.Value.(bool); ok && v {
			return true
		}
	}
	return false
}

// mergedRoleShape overlays the update fields onto the stored role and returns
// the four values checkConditionalPrivilege needs.
//
// **型は admin handler が入れる形に合わせる。** `target` は文字列、
// `condFormula` は `datatypes.JSON` (= []byte)、フラグは bool。
//
// **想定外の型は既存の値を残す。これは fail-closed ではない
// (#3037 レビュー 2 周目で訂正)。** 新しく来た値を捨てて古い値で判定する
// ので、**判定は古い値で通り、書き込みだけ新しい値で行われる**。現状の
// 呼び出し側は admin handler 1 つだけで型も合っている (`fields["policies"]`
// には `json.Marshal` の `[]byte` が入る) ので実害は無いが、呼び出しを
// 増やすときはここで落とすかどうかを考えること。
func mergedRoleShape(current *model.Role, fields map[string]any) (model.RoleTarget, []byte, []byte, bool, bool) {
	target := current.Target
	switch v := fields["target"].(type) {
	case model.RoleTarget:
		target = v
	case string:
		target = model.RoleTarget(v)
	}
	cond := []byte(current.CondFormula)
	switch v := fields["condFormula"].(type) {
	case datatypes.JSON:
		cond = v
	case []byte:
		cond = v
	case string:
		cond = []byte(v)
	}
	isModerator := current.IsModerator
	if v, ok := fields["isModerator"].(bool); ok {
		isModerator = v
	}
	isAdministrator := current.IsAdministrator
	if v, ok := fields["isAdministrator"].(bool); ok {
		isAdministrator = v
	}
	policies := []byte(current.Policies)
	switch v := fields["policies"].(type) {
	case datatypes.JSON:
		policies = v
	case []byte:
		policies = v
	case string:
		policies = []byte(v)
	}
	return target, cond, policies, isModerator, isAdministrator
}

// Delete removes a role.
func (s *Service) Delete(id string) error {
	if _, err := s.findRoleByID(id); err != nil {
		return err
	}
	if err := s.roleRepo.Delete(id); err != nil {
		return err
	}
	// 削除した role を assigned していた user 集合は分からないので、
	// 全 cache を flush する。admin 操作で頻度が低いので O(N) flush の
	// コストは許容範囲。
	s.invalidateRolePolicyCaches(id)
	return nil
}

// defaultPoliciesCache holds the immutable default policy map, built once at
// package init. DefaultPolicies hands this shared instance to read-only
// callers so high-traffic endpoints (meta calls it 3x/req, users/show, i)
// avoid a per-request 39-entry map allocation — previously the single largest
// allocation source (#1377, ~19% of all allocs in the HTTP bench), driving GC
// pressure / tail latency.
var defaultPoliciesCache = effectivepolicy.Defaults()

var mutableDefaultPolicyKeys = func() []string {
	keys := make([]string, 0, 1)
	for key, value := range defaultPoliciesCache {
		if _, mutable := cloneMutablePolicyValue(value); mutable {
			keys = append(keys, key)
		}
	}
	return keys
}()

// DefaultPolicies returns the shared, immutable Misskey default policies map.
//
// The returned map is shared across all callers and MUST NOT be mutated. Use
// DefaultPoliciesClone when you need to overlay meta / role overrides.
func DefaultPolicies() map[string]any {
	return defaultPoliciesCache
}

// DefaultPoliciesClone returns a fresh mutable copy of the default policies for
// callers that overlay or return values (e.g. GetUserPolicies merging meta /
// role overrides). Mutable policy values are cloned as well so callers cannot
// mutate the shared defaults through a returned slice.
func DefaultPoliciesClone() map[string]any {
	clone := maps.Clone(defaultPoliciesCache)
	for _, key := range mutableDefaultPolicyKeys {
		clone[key] = clonePolicyValue(defaultPoliciesCache[key])
	}
	return clone
}

func clonePolicyValue(value any) any {
	clone, _ := cloneMutablePolicyValue(value)
	return clone
}

func cloneMutablePolicyValue(value any) (any, bool) {
	switch value := value.(type) {
	case []string:
		// 空 slice を nil に潰さない (#2898)。JSON で `null` になり、
		// 配列を期待する frontend が壊れる。逆に nil も空 slice に変えない。
		// 型付きの nil は「未設定」、空 slice は「空の一覧」で、集約での意味が
		// 違う (normalizeStringSlice)。
		if value == nil {
			return value, true
		}
		return append(make([]string, 0, len(value)), value...), true
	case []any:
		if value == nil {
			return value, true
		}
		return append(make([]any, 0, len(value)), value...), true
	default:
		return value, false
	}
}

// MergeMetaPolicies returns the default policies overlaid with the instance's
// `meta.policies` JSON override — the upstream `{ ...DEFAULT_POLICIES,
// ...instance.policies }` shape used by both MetaEntityService.pack and
// admin/meta. Numeric overrides are coerced to the default's Go type so
// downstream consumers can type-assert safely (JSON decodes numbers as
// float64). Empty / invalid JSON yields the defaults unchanged (fail-soft).
func MergeMetaPolicies(rawPolicies []byte) map[string]any {
	base := DefaultPoliciesClone()
	if len(rawPolicies) == 0 {
		return base
	}
	var override map[string]any
	if err := json.Unmarshal(rawPolicies, &override); err != nil {
		return base
	}
	for k, v := range override {
		base[k] = coerceBasePolicy(k, base[k], v)
	}
	return base
}

// FindRole returns the role by id. アカウント移行のロール引き継ぎ (#2419) が
// `preserveAssignmentOnMoveAccount` を見るために使う。upstream は getRoles() で
// 全件取ってから find するが、移行 1 回あたりの assignment 数は少ないので
// id 引きで足りる。
func (s *Service) FindRole(roleID string) (*model.Role, error) {
	return s.findRoleByID(roleID)
}

// IsAlreadyAssigned reports whether err means the user already has the role.
// 呼び出し側 (core/move) が role パッケージの sentinel error に直接依存せずに
// 済むよう、判定をここで公開する。
func (s *Service) IsAlreadyAssigned(err error) bool {
	return errors.Is(err, ErrAlreadyAssigned)
}

// OptOutNotificationTypes returns the notification types userID has opted out
// of through role policy (#2898).
//
// 実体は optOutNotificationTypes policy の集約結果。値が無い / 型が違うときは
// nil (= 何も切らない) を返す。core/notification.PolicyResolver を満たす。
func (s *Service) OptOutNotificationTypes(userID string) []string {
	policies := s.GetUserPolicies(userID)
	v, ok := policies[PolicyOptOutNotificationTypes]
	if !ok {
		return nil
	}
	return normalizeStringSlice(v)
}
