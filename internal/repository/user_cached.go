package repository

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// CachedUserRepository wraps a UserRepository with a time-based per-userID
// cache for FindByID + FindProfileByUserID. ShowByID 経路はタイムライン描画
// で大量に呼ばれるが、user / user_profile 行の更新頻度は低いので、5 分 TTL
// + 全 mutation で per-userID invalidate するだけで hit 率がほぼ 100% に
// 張り付く (#300 3-3)。
//
// In-memory wrapper を選択した理由:
//   - role / emoji / meta cache (#300 3-5 / 3-6 / 3-1) と同じ既存パターンに
//     揃えるため。Redis 越しの user cache はインスタンス間共有という別の
//     利点があるが、out-of-band write が無い前提では in-memory で十分。
//   - ほとんどの user 系 mutation は `userRepo` 経由で invalidate する。
//     行ロックを含む local federation transaction のような専用 repository
//     は NewCachedLocalFederationRepository でこの cache に接続する。
//
// 注意: cached value はポインタ参照を直接返す。caller が User / UserProfile
// を mutate すると他の caller の view を破壊するので **read-only として扱う**。
// 既存実装も `FindByID` / `FindProfileByUserID` の戻り値を mutate していない
// (mutation は UpdateUser / UpdateProfile を介する) ので不変条件は保たれる。
type CachedUserRepository struct {
	UserRepository
	ttl time.Duration
	// maxEntries は users / profiles / byURI map それぞれの上限。size がこれに
	// 届いたタイミングの insert で expired entry を一括削除し、それでも届いて
	// いれば期限の残っているものからも捨てる。0 なら userCacheMaxEntries が
	// 使われる。
	maxEntries int

	mu       sync.RWMutex
	users    map[string]userCacheEntry
	profiles map[string]profileCacheEntry
	// invalidatedAt は「その userID を最後に invalidate した時刻」。
	// FindXxx は DB read を始めた時刻を控えておき、store 時に
	// invalidatedAt がそれ以降なら書き込みを捨てる。これが無いと
	//
	//   R: cache miss → DB SELECT (更新前の行を読む)
	//   W:                          UPDATE → invalidate()
	//   R:                                              store(更新前の行)
	//
	// の順で **更新前の値が TTL 分 (5 分) キャッシュに居座る**。
	// ブラウザを開いていると read は常時走るので実際に踏む (#2257)。
	invalidatedAt map[string]time.Time
	// uriInvalidatedAt は byURI 側の同等物。storeURIMissing は user 不在の
	// negative cache なので userID で守れず、URI 単位で判定する必要がある。
	uriInvalidatedAt map[string]time.Time
	// byURI は AP 由来 URI → user のキャッシュ。inbox worker の hot path
	// (federation.Resolver.ResolveActor) が毎リクエスト FindByURI を叩く
	// ため、これを cache せずに DB に行くと PR #566 で軽量化した HTTP
	// 受信 fast path に対して worker drain がボトルネックになる (#567)。
	byURI map[string]uriCacheEntry
	// urisByID は userID → その利用者を指している byURI のキー (#3664)。
	// invalidate は以前 byURI を全走査していたが、他のプロセスの書き込みでも
	// 捨てるようになり、全プロセスが全書き込みのたびに走査することになったので
	// 引けるようにした。byURI の正の entry を置き換える・消す・掃除する箇所は
	// すべて unindexURILocked を通し、索引と一致させる。invalidate は念のため
	// entry の userID も確かめてから消す。
	urisByID map[string][]string
	// allInvalidatedAt は最後に全体を捨てた時刻。staleLocked / uriStaleLocked
	// は、これ以降に始まっていない読み込みを書き戻させない (in-flight の読み
	// 込みを壊さない全消し)。
	allInvalidatedAt time.Time
	// sweptAt は、期限切れの entry を最後に全部の map から掃いた時刻
	// (sweepExpiredLocked)。
	sweptAt time.Time
	// onInvalidate は自プロセスのキャッシュを捨てた後に呼ぶ (#3664)。他の
	// プロセスへ伝える配線 (core/cachebus) が入る。構築時に 1 回だけ設定する。
	onInvalidate func(UserCacheInvalidation)
}

// UserCacheInvalidation describes the CachedUserRepository entries a write
// made stale. It is what the invalidation hook receives and what
// ApplyRemoteInvalidation applies from other processes, so it is JSON-encoded
// on the wire.
type UserCacheInvalidation struct {
	// IDs are user ids whose user / profile / URI entries must be dropped.
	IDs []string `json:"ids,omitempty"`
	// URIs are AP URIs whose byURI entry (positive or negative) must be
	// dropped. Set when a user with that URI is created.
	URIs []string `json:"uris,omitempty"`
	// All drops every entry.
	All bool `json:"all,omitempty"`
}

type userCacheEntry struct {
	user *model.User
	// storedAt は行を積んだ時刻。IncrementNotesCount が、書く前に積まれた行だけを
	// 足して使い続けるのに見る (#4585)。
	storedAt  time.Time
	expiresAt time.Time
	// missing=true は "DB に存在しない" を表す negative cache。pos は
	// nil pointer と区別したいので別フラグで持つ。
	missing bool
}

type profileCacheEntry struct {
	profile   *model.UserProfile
	expiresAt time.Time
	missing   bool
}

type uriCacheEntry struct {
	user      *model.User
	storedAt  time.Time // userCacheEntry.storedAt と同じ
	expiresAt time.Time
	missing   bool
}

// userCacheTTL は CachedUserRepository のデフォルト TTL。短すぎると
// timeline 描画で hit 率が落ち、長すぎると out-of-band の write が反映される
// まで lag が出る。admin / federation processor / signin はすべて当該 wrapper
// 経由で、別のプロセスの書き込みも pub/sub で伝わる (#3664) ので、TTL が効くのは
// wrapper を通らない書き込みと、他のプロセスからの通知を取りこぼしたときだけ
// だが、保守的に 5 分を採用する。
const userCacheTTL = 5 * time.Minute

// userCacheMaxEntries は per-map (users / profiles / byURI) のエントリ上限。
// 連合インスタンスでは reachable な remote user 数だけ unique ID lookup が
// 走り得る。期限切れは TTL ごとに掃く (sweepExpiredLocked) ので、ふだん残るのは
// 直近の TTL 2 回分までで、上限が効くのはその間に引いた数が多いとき。上限に
// 届いたら、期限の残っているものからも捨てる。
//
// メモリは 2 つに分けて見積もる。
//   - キー: 列の幅 (userCacheIDMaxLen / userCacheURIMaxLen) を超えない。幅は文字数で
//     数えるので、URI のキーは最大 2048 バイト (4 バイトの文字 512 個)。byURI が
//     上限まで埋まると、キーだけで最悪約 100MB、ASCII だけなら約 30MB
//   - 行: 構造体だけで model.User が 456 バイト、model.UserProfile が 536 バイト
//     (unsafe.Sizeof)。users と profiles が上限まで埋まると、それだけで約 50MB。
//     表示名・自己紹介・fields などの文字列と JSON はこの外にあり、その長さの分だけ
//     増える。FindByURI で引いた行は、byURI と users が同じものを指す
const userCacheMaxEntries = 50000

// userCacheIDMaxLen and userCacheURIMaxLen are the widths of user.id and
// user.uri (varchar(32) / varchar(512)).
//
// **列の幅を超える値は、どの行とも一致しない。** DB を引かずに「見つからない」と
// 答え、キャッシュにも積まない。積むと、呼び出し元が渡した文字列がそのまま
// map のキーになり、1 件の大きさに上限が無くなる (未認証で届く経路がある)。
// 引く前に分かっている「一致しえない」なので、storable と同じく DB の障害を
// 隠さない。
const (
	userCacheIDMaxLen  = 32
	userCacheURIMaxLen = 512
)

// bulkWarmLagAllowance is how long after an invalidation a bulk read must not
// refill the entry.
//
// FindManyByIDs / FindProfilesByUserIDs は毎回 DB を引くのでレプリカへ振られる。
// 複製が遅れていると、無効化の後に始めた読み込みでも更新の前の行が返るので、直近に
// 無効化した利用者の行は積まない。その利用者の行は、次の単発の読み込み (primary を
// 読む) が積む。長さは、ふつうの複製の遅れ (秒の単位) より十分に長くしてある。
const bulkWarmLagAllowance = time.Minute

// NewCachedUserRepository wraps inner with the default TTL.
func NewCachedUserRepository(inner UserRepository) *CachedUserRepository {
	return NewCachedUserRepositoryWithTTL(inner, userCacheTTL)
}

// NewCachedUserRepositoryWithTTL is the test-friendly constructor.
func NewCachedUserRepositoryWithTTL(inner UserRepository, ttl time.Duration) *CachedUserRepository {
	return newCachedUserRepository(inner, ttl, userCacheMaxEntries)
}

// newCachedUserRepository is the internal constructor that exposes maxEntries.
// Test-only entry point so the eviction path can be exercised without
// inserting 50k synthetic rows.
func newCachedUserRepository(inner UserRepository, ttl time.Duration, maxEntries int) *CachedUserRepository {
	if maxEntries <= 0 {
		maxEntries = userCacheMaxEntries
	}
	return &CachedUserRepository{
		UserRepository:   inner,
		ttl:              ttl,
		maxEntries:       maxEntries,
		users:            make(map[string]userCacheEntry),
		profiles:         make(map[string]profileCacheEntry),
		byURI:            make(map[string]uriCacheEntry),
		urisByID:         make(map[string][]string),
		invalidatedAt:    make(map[string]time.Time),
		uriInvalidatedAt: make(map[string]time.Time),
	}
}

// SetMaxEntriesForTest overrides the entry limit of each map. Tests only.
func (c *CachedUserRepository) SetMaxEntriesForTest(n int) {
	c.mu.Lock()
	if n <= 0 {
		c.maxEntries = userCacheMaxEntries
	} else {
		c.maxEntries = n
	}
	c.mu.Unlock()
}

// invalidate drops users[userID], profiles[userID], および byURI 内の同じ
// userID を持つ entry をすべて削除する。Mutation 系メソッドの末尾で呼ぶ。
//
// 当初は byURI を TTL に任せる設計だったが、Devin review #568 BUG-2 の
// 指摘通り FindByURI が cache 経由で stale な User struct (古い
// FollowingCount / IsSuspended 等) を最大 5 分返してしまう問題があり、
// FindByID 経路と一貫性が取れない。byURI map walk は最悪 O(maxEntries)
// だが mutation 経由でのみ発火するので per-request hot path には影響無し。
//
// **他のプロセスにも伝える (#3664)。** 自プロセスのキャッシュを捨ててから、
// SetInvalidationHook の hook に渡す。queue のプロセスがリモートの利用者を
// 更新 (凍結の反映、Update の受信など) しても、Web のプロセスは TTL (5 分) の
// 間古い行を返していた。
func (c *CachedUserRepository) invalidate(userID string) {
	if userID == "" {
		return
	}
	c.invalidateLocal(userID)
	c.notify(UserCacheInvalidation{IDs: []string{userID}})
}

// invalidateMany drops the entries of userIDs and reports them to the hook in
// one call.
func (c *CachedUserRepository) invalidateMany(userIDs []string) {
	if len(userIDs) == 0 {
		return
	}
	for _, id := range userIDs {
		c.invalidateLocal(id)
	}
	c.notify(UserCacheInvalidation{IDs: slices.Clone(userIDs)})
}

// invalidateLocal drops this process's entries for userID without calling the
// hook.
func (c *CachedUserRepository) invalidateLocal(userID string) {
	if userID == "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	delete(c.users, userID)
	delete(c.profiles, userID)
	for _, uri := range c.urisByID[userID] {
		if e, ok := c.byURI[uri]; ok && !e.missing && e.user != nil && e.user.ID == userID {
			delete(c.byURI, uri)
			c.uriInvalidatedAt[uri] = now
		}
	}
	delete(c.urisByID, userID)
	c.markInvalidatedLocked(userID, now)
	c.mu.Unlock()
}

// notify hands inv to the invalidation hook, if any.
func (c *CachedUserRepository) notify(inv UserCacheInvalidation) {
	if c.onInvalidate != nil {
		c.onInvalidate(inv)
	}
}

// SetInvalidationHook registers fn, called after every write through this
// wrapper has dropped (or, for IncrementNotesCount, updated) this process's
// entries (#3664). Call it once while
// wiring, before the repository is used.
func (c *CachedUserRepository) SetInvalidationHook(fn func(UserCacheInvalidation)) {
	c.onInvalidate = fn
}

// ApplyRemoteInvalidation drops the entries another process invalidated. It
// never calls the invalidation hook, so a received invalidation is not
// published again.
func (c *CachedUserRepository) ApplyRemoteInvalidation(inv UserCacheInvalidation) {
	if inv.All {
		c.invalidateAllLocal()
		return
	}
	for _, id := range inv.IDs {
		c.invalidateLocal(id)
	}
	for _, uri := range inv.URIs {
		c.invalidateURILocal(uri)
	}
}

// DropLocal drops every entry of this process without calling the
// invalidation hook, so no other process is told (#3723). It is what the
// cache list of internal/server calls (docs/architecture.md 4.4).
func (c *CachedUserRepository) DropLocal() {
	c.invalidateAllLocal()
}

// invalidateAllLocal drops every entry of this process. Reads in flight when
// it runs are not stored afterwards (see allInvalidatedAt).
func (c *CachedUserRepository) invalidateAllLocal() {
	now := time.Now()
	c.mu.Lock()
	clear(c.users)
	clear(c.profiles)
	clear(c.byURI)
	clear(c.urisByID)
	// 個別の印は全体の印が包含するので捨ててよい (残すと上限まで溜まる)。
	clear(c.invalidatedAt)
	clear(c.uriInvalidatedAt)
	c.allInvalidatedAt = now
	c.mu.Unlock()
}

// markInvalidatedLocked records the invalidation instant for userID and
// prunes entries that can no longer affect any in-flight read (older than
// the cache TTL). Caller must hold c.mu.
func (c *CachedUserRepository) markInvalidatedLocked(userID string, now time.Time) {
	if userID != "" {
		c.invalidatedAt[userID] = now
	}
	if len(c.invalidatedAt) > c.maxEntries {
		cutoff := now.Add(-c.ttl)
		for k, t := range c.invalidatedAt {
			if t.Before(cutoff) {
				delete(c.invalidatedAt, k)
			}
		}
	}
	if len(c.uriInvalidatedAt) > c.maxEntries {
		cutoff := now.Add(-c.ttl)
		for k, t := range c.uriInvalidatedAt {
			if t.Before(cutoff) {
				delete(c.uriInvalidatedAt, k)
			}
		}
	}
}

// staleLocked reports whether a read that started at readStart may no longer
// be stored: true when userID was invalidated at or after readStart.
// Caller must hold c.mu.
func (c *CachedUserRepository) staleLocked(userID string, readStart time.Time) bool {
	if !c.allInvalidatedAt.IsZero() && !c.allInvalidatedAt.Before(readStart) {
		return true
	}
	t, ok := c.invalidatedAt[userID]
	return ok && !t.Before(readStart)
}

// uriStaleLocked is staleLocked for the byURI map. Caller must hold c.mu.
func (c *CachedUserRepository) uriStaleLocked(uri string, readStart time.Time) bool {
	if !c.allInvalidatedAt.IsZero() && !c.allInvalidatedAt.Before(readStart) {
		return true
	}
	t, ok := c.uriInvalidatedAt[uri]
	return ok && !t.Before(readStart)
}

// Invalidate is the public counterpart of invalidate. Out-of-band code paths
// that bypass this wrapper (例: テスト) can call it to force a refresh.
func (c *CachedUserRepository) Invalidate(userID string) {
	c.invalidate(userID)
}

// FindByID returns the cached user for id, falling through to the inner repo
// on miss / expiry. Errors other than not-found are returned unchanged and
// **never cached** so transient DB errors recover on the next call.
func (c *CachedUserRepository) FindByID(id string) (*model.User, error) {
	if !storable(id) || !colfit.Fits(id, userCacheIDMaxLen) {
		return nil, ErrNotFound
	}
	if id == "" {
		return c.UserRepository.FindByID(id)
	}
	c.mu.RLock()
	if e, ok := c.users[id]; ok && time.Now().Before(e.expiresAt) {
		c.mu.RUnlock()
		if e.missing {
			return nil, gorm.ErrRecordNotFound
		}
		return e.user, nil
	}
	c.mu.RUnlock()

	readStart := time.Now()
	u, err := c.UserRepository.FindByID(id)
	if err != nil {
		// 「見つからない」は negative-cache する。timeline 描画で
		// 削除済みユーザーへの参照が大量に来る可能性に備える。それ
		// 以外の err は cache せず caller に返して上位で扱わせる。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.storeUserMissing(id, readStart)
			return nil, err
		}
		return nil, err
	}
	c.storeUser(id, u, readStart)
	return u, nil
}

// FindProfileByUserID returns the cached profile for userID with the same
// negative-cache semantics as FindByID.
func (c *CachedUserRepository) FindProfileByUserID(userID string) (*model.UserProfile, error) {
	if !storable(userID) || !colfit.Fits(userID, userCacheIDMaxLen) {
		return nil, ErrNotFound
	}
	if userID == "" {
		return c.UserRepository.FindProfileByUserID(userID)
	}
	c.mu.RLock()
	if e, ok := c.profiles[userID]; ok && time.Now().Before(e.expiresAt) {
		c.mu.RUnlock()
		if e.missing {
			return nil, gorm.ErrRecordNotFound
		}
		return e.profile, nil
	}
	c.mu.RUnlock()

	readStart := time.Now()
	p, err := c.UserRepository.FindProfileByUserID(userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.storeProfileMissing(userID, readStart)
			return nil, err
		}
		return nil, err
	}
	c.storeProfile(userID, p, readStart)
	return p, nil
}

// storeUser caches u under id unless the entry was invalidated while the
// DB read (started at readStart) was in flight. See invalidatedAt.
func (c *CachedUserRepository) storeUser(id string, u *model.User, readStart time.Time) {
	c.mu.Lock()
	if !c.staleLocked(id, readStart) {
		c.evictExpiredUsersLocked()
		c.users[id] = userCacheEntry{user: u, storedAt: time.Now(), expiresAt: time.Now().Add(c.ttl)}
	}
	c.mu.Unlock()
}

func (c *CachedUserRepository) storeUserMissing(id string, readStart time.Time) {
	c.mu.Lock()
	if !c.staleLocked(id, readStart) {
		c.evictExpiredUsersLocked()
		c.users[id] = userCacheEntry{missing: true, expiresAt: time.Now().Add(c.ttl)}
	}
	c.mu.Unlock()
}

func (c *CachedUserRepository) storeProfile(userID string, p *model.UserProfile, readStart time.Time) {
	c.mu.Lock()
	if !c.staleLocked(userID, readStart) {
		c.evictExpiredProfilesLocked()
		c.profiles[userID] = profileCacheEntry{profile: p, expiresAt: time.Now().Add(c.ttl)}
	}
	c.mu.Unlock()
}

func (c *CachedUserRepository) storeProfileMissing(userID string, readStart time.Time) {
	c.mu.Lock()
	if !c.staleLocked(userID, readStart) {
		c.evictExpiredProfilesLocked()
		c.profiles[userID] = profileCacheEntry{missing: true, expiresAt: time.Now().Add(c.ttl)}
	}
	c.mu.Unlock()
}

// FindByURI returns the cached user for a remote AP URI, falling through
// to the inner repo on miss / expiry. AP inbox worker の hot path から
// 毎 request で呼ばれるため cache が effective: 同じ remote actor 由来の
// activity が連続して届く federation 受信は典型的に高 hit-ratio。
//
// negative cache 含む semantic は FindByID と同じ。URI は actor の
// canonical id (lifetime-stable) なので invalidate は通常 TTL 任せだが、
// 別経路で user row が更新された場合に refresh されるよう同期 store する
// FindByID 経路と TTL を揃える。
func (c *CachedUserRepository) FindByURI(uri string) (*model.User, error) {
	if !storable(uri) || !colfit.Fits(uri, userCacheURIMaxLen) {
		return nil, ErrNotFound
	}
	if uri == "" {
		return c.UserRepository.FindByURI(uri)
	}
	c.mu.RLock()
	if e, ok := c.byURI[uri]; ok && time.Now().Before(e.expiresAt) {
		c.mu.RUnlock()
		if e.missing {
			return nil, gorm.ErrRecordNotFound
		}
		return e.user, nil
	}
	c.mu.RUnlock()

	readStart := time.Now()
	u, err := c.UserRepository.FindByURI(uri)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.storeURIMissing(uri, readStart)
			return nil, err
		}
		return nil, err
	}
	c.storeURI(uri, u, readStart)
	// FindByID 経路の cache にも入れておく。worker は両方の lookup を
	// する経路があり、片方 miss → DB → 反対側だけ updated は無駄なので。
	c.storeUser(u.ID, u, readStart)
	return u, nil
}

func (c *CachedUserRepository) storeURI(uri string, u *model.User, readStart time.Time) {
	c.mu.Lock()
	// URI 単位と userID 単位の両方を見る。URI が未 cache のまま user 側だけ
	// invalidate された場合は uriInvalidatedAt に印が付かないため。
	if !c.uriStaleLocked(uri, readStart) && !(u != nil && c.staleLocked(u.ID, readStart)) {
		c.evictExpiredURIsLocked()
		c.unindexURILocked(uri)
		c.byURI[uri] = uriCacheEntry{user: u, storedAt: time.Now(), expiresAt: time.Now().Add(c.ttl)}
		if u != nil && u.ID != "" {
			c.urisByID[u.ID] = append(c.urisByID[u.ID], uri)
		}
	}
	c.mu.Unlock()
}

// unindexURILocked removes uri from urisByID of the user its current byURI
// entry points to. Call it before that entry is replaced or deleted. Caller
// must hold c.mu.
func (c *CachedUserRepository) unindexURILocked(uri string) {
	e, ok := c.byURI[uri]
	if !ok || e.missing || e.user == nil {
		return
	}
	uris := c.urisByID[e.user.ID]
	for i, u := range uris {
		if u == uri {
			uris = append(uris[:i], uris[i+1:]...)
			break
		}
	}
	if len(uris) == 0 {
		delete(c.urisByID, e.user.ID)
	} else {
		c.urisByID[e.user.ID] = uris
	}
}

func (c *CachedUserRepository) storeURIMissing(uri string, readStart time.Time) {
	c.mu.Lock()
	if !c.uriStaleLocked(uri, readStart) {
		c.evictExpiredURIsLocked()
		c.unindexURILocked(uri)
		c.byURI[uri] = uriCacheEntry{missing: true, expiresAt: time.Now().Add(c.ttl)}
	}
	c.mu.Unlock()
}

// sweepExpiredLocked drops the expired entries of every map, at most once per
// TTL. Caller must hold c.mu.
//
// 件数が上限に届くまで待つと、期限切れの行を最大 userCacheMaxEntries 件持ち
// 続ける。どの行も、もう返されることは無い。積むついでに TTL ごとに 1 回だけ掃く
// ので、走査の回数は積む回数に比例しない。
//
// 無効化の印も、進行中の読み込みに効かなくなったものは消す。一括の取得は
// bulkWarmLagAllowance だけ前の印まで見るので、TTL とそれの長い方まで残す。
func (c *CachedUserRepository) sweepExpiredLocked(now time.Time) {
	if now.Sub(c.sweptAt) < c.ttl {
		return
	}
	c.sweptAt = now
	for k, e := range c.users {
		if now.After(e.expiresAt) {
			delete(c.users, k)
		}
	}
	for k, e := range c.profiles {
		if now.After(e.expiresAt) {
			delete(c.profiles, k)
		}
	}
	for k, e := range c.byURI {
		if now.After(e.expiresAt) {
			c.unindexURILocked(k)
			delete(c.byURI, k)
		}
	}
	cutoff := now.Add(-max(c.ttl, bulkWarmLagAllowance))
	for k, t := range c.invalidatedAt {
		if t.Before(cutoff) {
			delete(c.invalidatedAt, k)
		}
	}
	for k, t := range c.uriInvalidatedAt {
		if t.Before(cutoff) {
			delete(c.uriInvalidatedAt, k)
		}
	}
}

// evictExpiredUsersLocked は、TTL ごとの掃除 (sweepExpiredLocked) をしてから、
// users map のサイズが maxEntries に届いていたら、期限切れエントリを一括削除して
// memory growth を抑える。呼び出し側で c.mu.Lock 済みである必要がある。
//
// **期限切れを消しても上限以上なら、残りからも捨てる。** 期限切れだけを消す形
// だと、TTL の間に上限を超える数のキーを送り続けるだけで、件数が上限を超えて
// 増え続け、積むたびに全件を走査して 1 件も消せなくなる。捨てる相手は map の
// 走査順 (不定) で選ぶ。キャッシュなので、捨てても次に引くときに DB から戻る。
// 毎回の走査を避けるため、上限より userCacheEvictSlack だけ下まで減らす。
func (c *CachedUserRepository) evictExpiredUsersLocked() {
	now := time.Now()
	c.sweepExpiredLocked(now)
	if len(c.users) < c.maxEntries {
		return
	}
	for k, e := range c.users {
		if now.After(e.expiresAt) {
			delete(c.users, k)
		}
	}
	target := c.evictTarget()
	for k := range c.users {
		if len(c.users) <= target {
			break
		}
		delete(c.users, k)
	}
}

func (c *CachedUserRepository) evictExpiredProfilesLocked() {
	now := time.Now()
	c.sweepExpiredLocked(now)
	if len(c.profiles) < c.maxEntries {
		return
	}
	for k, e := range c.profiles {
		if now.After(e.expiresAt) {
			delete(c.profiles, k)
		}
	}
	target := c.evictTarget()
	for k := range c.profiles {
		if len(c.profiles) <= target {
			break
		}
		delete(c.profiles, k)
	}
}

func (c *CachedUserRepository) evictExpiredURIsLocked() {
	now := time.Now()
	c.sweepExpiredLocked(now)
	if len(c.byURI) < c.maxEntries {
		return
	}
	for k, e := range c.byURI {
		if now.After(e.expiresAt) {
			c.unindexURILocked(k)
			delete(c.byURI, k)
		}
	}
	target := c.evictTarget()
	for k := range c.byURI {
		if len(c.byURI) <= target {
			break
		}
		c.unindexURILocked(k)
		delete(c.byURI, k)
	}
}

// userCacheEvictSlack is the share of maxEntries (1/8) freed when live
// entries have to be dropped.
const userCacheEvictSlack = 8

// evictTarget returns the size a full map is brought down to. It is below
// maxEntries, so a single store that follows the eviction always fits.
// 一括の取得 (FindManyByIDs / FindProfilesByUserIDs) は、掃除 1 回のあとに
// 見つかった行をまとめて積むので、その件数の分だけ一時的に上限を超える
// (積むのは DB にある行だけで、次の格納で戻る)。
func (c *CachedUserRepository) evictTarget() int {
	return c.maxEntries - 1 - c.maxEntries/userCacheEvictSlack
}

// --- mutating methods: delegate then invalidate -----------------------------

// Create persists a new user row. URI が指定されている場合は byURI cache の
// 該当 entry を必ず削除する (#567 / #568 fix): federation.Resolver は
// FindByURI miss → DB miss → 負 cache → 同 URI で remote fetch + Create
// → 次の FindByURI で stale 負 cache hit という flow を踏むため、Create
// 時の URI cache invalidation が無いと作ったばかりの user を 404 として
// 返してしまう。
func (c *CachedUserRepository) Create(u *model.User) error {
	if err := c.UserRepository.Create(u); err != nil {
		return err
	}
	if u != nil {
		c.invalidate(u.ID)
		if u.URI != nil && *u.URI != "" {
			c.invalidateURI(*u.URI)
		}
	}
	return nil
}

// invalidateURI drops the byURI cache entry for the given uri. URI を
// 知っている呼び出し側専用 (例: Create / Update でリモート user を作る /
// 更新するとき)。byURI map の負 cache が CREATE と競合して 404 を返す
// 問題への対処 (#568)。
//
// 他のプロセスにも伝える (invalidate と同じ)。他のプロセスに「その URI の
// 利用者は居ない」が残ると、そのプロセスの受信は作られた利用者を見つけられず、
// 取り直して作ろうとする。
func (c *CachedUserRepository) invalidateURI(uri string) {
	if uri == "" {
		return
	}
	c.invalidateURILocal(uri)
	c.notify(UserCacheInvalidation{URIs: []string{uri}})
}

// invalidateURILocal drops this process's byURI entry for uri without calling
// the hook.
func (c *CachedUserRepository) invalidateURILocal(uri string) {
	if uri == "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	c.unindexURILocked(uri)
	delete(c.byURI, uri)
	c.uriInvalidatedAt[uri] = now
	c.markInvalidatedLocked("", now)
	c.mu.Unlock()
}

// InvalidateURI is the public counterpart of invalidateURI for callers that
// know they have just persisted a user with a given URI.
func (c *CachedUserRepository) InvalidateURI(uri string) {
	c.invalidateURI(uri)
}

func (c *CachedUserRepository) UpdateUser(userID string, fields map[string]any) error {
	if err := c.UserRepository.UpdateUser(userID, fields); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

// WakeFromHibernation invalidates the cached row when it woke the user (#4019).
func (c *CachedUserRepository) WakeFromHibernation(userID string) (bool, error) {
	woke, err := c.UserRepository.WakeFromHibernation(userID)
	if err != nil {
		return false, err
	}
	if woke {
		c.invalidate(userID)
	}
	return woke, nil
}

// SetAccountCreatedAtIfNull invalidates the cached row after a write (#3465).
func (c *CachedUserRepository) SetAccountCreatedAtIfNull(userID string, createdAt time.Time) (bool, error) {
	set, err := c.UserRepository.SetAccountCreatedAtIfNull(userID, createdAt)
	if err != nil {
		return false, err
	}
	if set {
		c.invalidate(userID)
	}
	return set, nil
}

func (c *CachedUserRepository) UpdateProfile(userID string, fields map[string]any) error {
	if err := c.UserRepository.UpdateProfile(userID, fields); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

// ConfirmEmail invalidates the cached profile after the confirmation.
func (c *CachedUserRepository) ConfirmEmail(userID, code string) error {
	if err := c.UserRepository.ConfirmEmail(userID, code); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

// RemoveBackupCode invalidates the cache after consuming a 2FA backup code.
//
// **override しないと消したコードがまた通る** (#2862)。profile はここで 5 分
// キャッシュされるので、embed のまま素通しすると `array_remove` で DB から
// 消えたコードがキャッシュ上には残る。予約 (SETNX、TTL 120s) が切れたあと
// キャッシュが切れるまでの窓では、`ConsumeBackupCode` が一致し、予約も通り、
// `array_remove` は no-op で成功するので**ログインが成立する**。
// signin が `UpdateProfile` から乗り換えた結果、そこにあった invalidate が
// 落ちて生まれた穴だった。
func (c *CachedUserRepository) RemoveBackupCode(userID, code string) error {
	if err := c.UserRepository.RemoveBackupCode(userID, code); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

// HardDeleteUser invalidates the cache after removing the row.
//
// 実際には削除の前に `isDeleted` を立てる経路 (UpdateUser 経由で invalidate
// 済み) を通るので現状は素通しでも表に出ないが、**wrapper の不変条件を
// 破ったまま残すと次に前提が変わったときに気付けない** (#2862)。
func (c *CachedUserRepository) HardDeleteUser(userID string) error {
	if err := c.UserRepository.HardDeleteUser(userID); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

// RevokeDeletedLocalCredentials invalidates cached user and profile secrets.
func (c *CachedUserRepository) RevokeDeletedLocalCredentials(userID string) error {
	if err := c.UserRepository.RevokeDeletedLocalCredentials(userID); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

// **DeleteOrphanRemoteUsers は意図的に override しない** (#2862)。
//
// 消えた userID を返さないので個別に invalidate できず、`invalidate("")` は
// no-op (`userID == ""` の early return)。全消し (`invalidateAllLocal`、#3664 で
// 他のプロセスから溢れた通知を受けるために足した) はあるが、後始末のバッチの
// たびに全プロセスのキャッシュを空にするほどの影響ではないので使わない。
//
// 残る影響は「削除済みの remote user が最大 TTL 分キャッシュに残る」だけで、
// 対象は grace 期間を過ぎた非活動ユーザー。**この 1 つだけが override されて
// いないのは漏れではない**ので、消して回らないこと。

// EnableTwoFactor invalidates the cached profile when 2FA was enabled.
func (c *CachedUserRepository) EnableTwoFactor(userID, tempSecret string, backupCodes []string) (bool, error) {
	enabled, err := c.UserRepository.EnableTwoFactor(userID, tempSecret, backupCodes)
	if err != nil || !enabled {
		return enabled, err
	}
	c.invalidate(userID)
	return true, nil
}

func (c *CachedUserRepository) UpdatePasswordIfCurrent(userID, currentHash, newHash string) (bool, error) {
	updated, err := c.UserRepository.UpdatePasswordIfCurrent(userID, currentHash, newHash)
	if err != nil || !updated {
		return updated, err
	}
	c.invalidate(userID)
	return true, nil
}

func (c *CachedUserRepository) CreateProfile(profile *model.UserProfile) error {
	if err := c.UserRepository.CreateProfile(profile); err != nil {
		return err
	}
	if profile != nil {
		c.invalidate(profile.UserID)
	}
	return nil
}

func (c *CachedUserRepository) IncrementFollowingCount(userID string, delta int) error {
	if err := c.UserRepository.IncrementFollowingCount(userID, delta); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

func (c *CachedUserRepository) IncrementFollowersCount(userID string, delta int) error {
	if err := c.UserRepository.IncrementFollowersCount(userID, delta); err != nil {
		return err
	}
	c.invalidate(userID)
	return nil
}

func (c *CachedUserRepository) IncrementFollowingCounts(userIDs []string, delta int) error {
	if err := c.UserRepository.IncrementFollowingCounts(userIDs, delta); err != nil {
		return err
	}
	c.invalidateMany(userIDs)
	return nil
}

func (c *CachedUserRepository) IncrementFollowersCounts(userIDs []string, delta int) error {
	if err := c.UserRepository.IncrementFollowersCounts(userIDs, delta); err != nil {
		return err
	}
	c.invalidateMany(userIDs)
	return nil
}

func (c *CachedUserRepository) IncrementNotesCount(userID string, delta int, at time.Time) error {
	writeStart := time.Now()
	if err := c.UserRepository.IncrementNotesCount(userID, delta, at); err != nil {
		return err
	}
	c.addNotesCountLocal(userID, delta, at, writeStart)
	// 他のプロセスは、今までどおり行を捨てて読み直す。
	c.notify(UserCacheInvalidation{IDs: []string{userID}})
	return nil
}

// addNotesCountLocal applies a committed notesCount change to this process's
// entries for userID instead of dropping them (#4585). The profile is not
// touched by the write, so its entry stays.
//
// リモートのノートを受けるたびに呼ばれるので、捨てると、続けて投稿する人の
// 受信のたびに投稿者を引き直す。
//
// **足してよいのは、書く前に積んだ行だけ。** 書いている間に積まれた行は、書いた後の
// 値を読んだかもしれず、足すと二重になるので捨てる。飛んでいる読み込みは、
// invalidate と同じ印で積ませない。updatedAt は DB に書いた値 (at) と同じにする。
// 行は読み手と共有しているので、複製してから変える。
func (c *CachedUserRepository) addNotesCountLocal(userID string, delta int, at, writeStart time.Time) {
	if userID == "" {
		return
	}
	bump := func(u *model.User) *model.User {
		cp := *u
		cp.NotesCount += delta
		if delta > 0 {
			cp.UpdatedAt = &at
		}
		return &cp
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.users[userID]; ok {
		if e.missing || !e.storedAt.Before(writeStart) {
			delete(c.users, userID)
		} else {
			e.user = bump(e.user)
			c.users[userID] = e
		}
	}
	for _, uri := range slices.Clone(c.urisByID[userID]) {
		e, ok := c.byURI[uri]
		if !ok || e.missing || e.user == nil || e.user.ID != userID {
			continue
		}
		if e.storedAt.Before(writeStart) {
			e.user = bump(e.user)
			c.byURI[uri] = e
			continue
		}
		c.unindexURILocked(uri)
		delete(c.byURI, uri)
	}
	c.markInvalidatedLocked(userID, time.Now())
}

// FindManyByIDs delegates to the inner repo and warms the per-userID cache
// with the returned rows. これにより users/show バルク経路 (#503) の結果が
// 直後の ShowByID / FindByID で hit するようになる (Devin review #552 FLAG-1)。
// missing rows は inner が silently skip するため negative-cache は付けない
// (どの ID が抜けたかは戻り値からは判別できないため、別 round-trip での
// FindByID が走った時に negative-cache する経路に任せる)。
func (c *CachedUserRepository) FindManyByIDs(ids []string) ([]*model.User, error) {
	ids = storableIDs(ids)
	// **単発の経路と同じく readStart を取る** (#2862)。取らずに warm すると、
	// この read が飛んでいる最中に確定した更新を**古い行で塗り直す**。
	// 単発側は #2257 で塞いだが bulk が残っていた。攻撃者が大きな bulk read を
	// 投げれば窓は好きなだけ広げられる。
	readStart := time.Now()
	users, err := c.UserRepository.FindManyByIDs(ids)
	if err != nil {
		return nil, err
	}
	if len(users) > 0 {
		c.mu.Lock()
		c.evictExpiredUsersLocked()
		expiry := time.Now().Add(c.ttl)
		for _, u := range users {
			if u != nil && u.ID != "" && !c.staleLocked(u.ID, readStart.Add(-bulkWarmLagAllowance)) {
				c.users[u.ID] = userCacheEntry{user: u, storedAt: time.Now(), expiresAt: expiry}
			}
		}
		c.mu.Unlock()
	}
	return users, nil
}

// FindProfilesByUserIDs is the profile counterpart of FindManyByIDs:
// バルクで返ってきた行を per-userID cache に warm する。
func (c *CachedUserRepository) FindProfilesByUserIDs(userIDs []string) ([]*model.UserProfile, error) {
	// FindManyByIDs と同じ理由で readStart を取る (#2862)。**こちらは影響が重い** —
	// profile は `twoFactorBackupSecret` と `password` を持つので、古い行を
	// 焼き直すと消費済みのバックアップコードや旧パスワードのハッシュが復活する。
	readStart := time.Now()
	profiles, err := c.UserRepository.FindProfilesByUserIDs(userIDs)
	if err != nil {
		return nil, err
	}
	if len(profiles) > 0 {
		c.mu.Lock()
		c.evictExpiredProfilesLocked()
		expiry := time.Now().Add(c.ttl)
		for _, p := range profiles {
			if p != nil && p.UserID != "" && !c.staleLocked(p.UserID, readStart.Add(-bulkWarmLagAllowance)) {
				c.profiles[p.UserID] = profileCacheEntry{profile: p, expiresAt: expiry}
			}
		}
		c.mu.Unlock()
	}
	return profiles, nil
}
