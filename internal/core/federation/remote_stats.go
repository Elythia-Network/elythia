package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/safehttp"
	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/sync/singleflight"
)

// RemoteUserStats represents counts fetched from a remote Misskey-compatible
// instance via /api/users/show.
type RemoteUserStats struct {
	NotesCount     int
	FollowersCount int
	FollowingCount int
}

// remoteStatsTTL は positive cache 有効期間 (= remote が valid response を返した
// 場合)。counter は数分単位で動くが、毎 request 取りに行くと remote 負荷が
// 大きいので 1 時間で fold (#943)。
const remoteStatsTTL = 1 * time.Hour

// remoteStatsNegativeTTL は negative cache 有効期間 (= remote が 4xx / timeout /
// malformed JSON を返した場合)。一時的な downtime / Mastodon のような互換性無し
// instance を 1h 単位で負キャッシュすると stale 期間が長過ぎるため 5 分に短縮
// (#943 review)。
const remoteStatsNegativeTTL = 5 * time.Minute

// remoteCreatedAtHostDownTTL は、FetchAccountCreatedAt か Fetch で時間切れか接続
// 失敗になったホストへ取りに行かない期間 (#3465、#4557)。404 や別人の応答では
// 止めない。
const remoteCreatedAtHostDownTTL = 5 * time.Minute

// remoteStatsTimeout は remote /api/users/show の単一 fetch timeout。
const remoteStatsTimeout = 5 * time.Second

// remoteStatsFetchTimeout caps one whole fetch of the counts, which asks the
// Misskey-compat and then the Mastodon-compat endpoint.
const remoteStatsFetchTimeout = 2 * remoteStatsTimeout

// maxRemoteStatsFetches caps the count fetches running at the same time.
//
// 取得は呼び出し側が待つのをやめた後も続ける (#4557) ので、要求の数では
// 抑えられない。空きを待つのも remoteStatsFetchTimeout までで、待った時間は取得の
// 期限に含めない (含めると、応答する相手まで時間切れと覚える)。
const maxRemoteStatsFetches = 64

// maxRemoteStatsFetchesPerHost caps the count fetches running against one host,
// so that a host which answers slowly cannot take all of maxRemoteStatsFetches.
const maxRemoteStatsFetchesPerHost = 4

// remoteStatsCacheSize は LRU cache の最大 entry 数 (#945)。 unique
// (host, username) 組み合わせがこれを超えると最古使用の entry から evict
// される。10000 で typical instance の active remote user 数を十分覆える
// (1 entry あたり ~80 byte → 上限 800KB 程度の memory footprint)。
const remoteStatsCacheSize = 10000

// RemoteStatsFetcher fetches notes/followers/following counts from a remote
// Misskey-compatible instance and caches the result.
//
// Misskey TS の users/show は自インスタンスで観測した範囲のみ集計するため、
// remote user の counts が実体より小さく出る (#943)。本 fetcher は user の
// origin instance の /api/users/show を叩いて公開 counts を取得し、上書き
// 表示することで「リモートサーバー上の実値」を反映する mk-go 独自拡張。
//
// 失敗時は静かに nil を返す (= caller は local 観測値を fallback として使う)。
// 同一 (host, username) への並行 fetch は singleflight で fold する。
//
// SSRF 対策として fetcher は safehttp の SSRF-safe transport を使い、host が
// localhost / private IP / metadata service に解決される場合は接続前に
// reject する (allowedPrivateNetworks で個別許可可)。
//
// cache は size-bounded LRU (hashicorp/golang-lru/v2) で構成し、unique
// (host, username) 組み合わせの増加に対する unbounded growth を防ぐ (#945)。
// TTL は per-entry で持ち、read 時に判定する (LRU library 自体は size
// eviction のみで TTL を扱わない)。
type RemoteStatsFetcher struct {
	client *http.Client
	cache  *lru.Cache[string, cachedRemoteStats]
	// createdCache は FetchAccountCreatedAt の結果 (#3465)。統計とは別に持つ
	// (統計は Mastodon 系へも fallback するが、作成日時は Misskey 系だけに
	// 聞くので、片方の負キャッシュがもう片方を止めないようにする)。
	createdCache *lru.Cache[string, cachedAccountCreatedAt]
	// createdHostDown は FetchAccountCreatedAt か Fetch で応答しなかった (時間切れ・
	// 接続失敗) ホストと、その時刻 (#3465、#4557)。どちらも同じ API を叩くので、
	// 1 つを両方が見る。値のキャッシュではなく取得の間引きなので、
	// DropLocal でも捨てない (#3776)。
	createdHostDown *lru.Cache[string, time.Time]
	// fetchSlots は Fetch の取得の同時数 (#4557)。
	fetchSlots chan struct{}
	// hostSlots は Fetch の取得のホストごとの同時数 (#4557)。使っている間に LRU から
	// 落ちると、そのホストの上限は一時的に緩むが、全体の上限は fetchSlots が守る。
	hostSlots *lru.Cache[string, chan struct{}]
	group     singleflight.Group
	// dropMu は gen を守る。cache と createdCache は自前で排他するが、番号を比べる
	// ことと積むことを 1 つのロックの中で行うために使う。
	dropMu sync.Mutex
	// gen は DropLocal で進める世代の番号 (#3776)。取得は singleflight の中で
	// ロックの外を走るので、捨てる前に始めた取得の結果を、捨てた後に積まないために
	// 使う。
	gen       uint64
	userAgent string
	// hostAllowed は連合ポリシー (blockedHosts / federation モード) の判定。
	// 未配線なら全ホストへ出す (従来の挙動)。
	hostAllowed func(host string) bool
}

type cachedRemoteStats struct {
	stats   *RemoteUserStats
	fetched time.Time
	ttl     time.Duration
}

type cachedAccountCreatedAt struct {
	createdAt *time.Time
	fetched   time.Time
	ttl       time.Duration
}

// NewRemoteStatsFetcher constructs a fetcher with a SSRF-safe HTTP transport
// built from allowedPrivateNetworks (= config.AllowedPrivateNetworks 互換) と
// optional safehttp.Option (e.g. WithProxy)。
//
// userAgent は outbound request に set する User-Agent header 値で、通常は
// `cfg.UserAgent` (= `Elythia/<ver> (<url>)` 形式) を渡す。空欄なら header は
// 設定しない (= Go default の `Go-http-client/1.1` が送られる、test path)。
//
// urlpreview / mediaproxy と同じく safehttp 経由で組み立てる pattern (#943
// review SSRF guard)。
//
// hostAllowed is the federation gate: a host it rejects is never asked. nil
// asks every host (tests only). 無くても統計は取れてしまい、外れても利用者からは
// 見えないので、構築子の必須の引数で受ける (#3823)。
func NewRemoteStatsFetcher(allowedPrivateNetworks []string, userAgent string, hostAllowed func(host string) bool, opts ...safehttp.Option) *RemoteStatsFetcher {
	// プロキシへの接続で失敗した要求を次のプロキシで送り直す (#4291)。プロキシが
	// 1 つ以下なら何もしないので、常に重ねる。
	transport := safehttp.ProxyFailover(safehttp.NewSSRFSafeTransport(allowedPrivateNetworks, opts...))
	f := newFetcherWithClient(&http.Client{
		Transport: transport,
		Timeout:   remoteStatsTimeout,
	}, remoteStatsCacheSize)
	f.userAgent = userAgent
	f.hostAllowed = hostAllowed
	return f
}

// newRemoteStatsFetcherWithTransport はテスト専用 constructor。redirectTransport
// 等で httptest server に向け直したい場合に使う。production では
// NewRemoteStatsFetcher を使うこと。
func newRemoteStatsFetcherWithTransport(rt http.RoundTripper) *RemoteStatsFetcher {
	return newRemoteStatsFetcherWithCacheSize(rt, remoteStatsCacheSize)
}

// newRemoteStatsFetcherWithCacheSize はテスト専用 constructor で cache cap
// を override する。production で eviction を起こすには 10000 entry 必要で
// 単体テスト上現実的でないため、size を override して LRU 挙動を verify する。
func newRemoteStatsFetcherWithCacheSize(rt http.RoundTripper, cacheSize int) *RemoteStatsFetcher {
	return newFetcherWithClient(&http.Client{
		Transport: rt,
		Timeout:   remoteStatsTimeout,
	}, cacheSize)
}

// SetTransport replaces the transport of the fetcher, keeping its timeout.
// The transport must apply the same SSRF guard (safehttp.NewSSRFSafeTransport).
//
// サーバーは外向きの共有の Transport を渡す。同じ相手への接続を他の経路と
// 使い回し (#3591)、要求を用途ごとに数える (#4303) ため。
func (f *RemoteStatsFetcher) SetTransport(rt http.RoundTripper) {
	f.client = &http.Client{Transport: rt, Timeout: f.client.Timeout}
}

// newFetcherWithClient は cache 構築まで含めた共通 constructor。
// production の remoteStatsCacheSize は compile-time const (10000 > 0) のため
// lru.New が error を返す経路には到達しない (lru.New は size <= 0 でのみ
// error)。test 経由で size <= 0 が渡された場合は 1 entry で fallback。
func newFetcherWithClient(client *http.Client, cacheSize int) *RemoteStatsFetcher {
	if cacheSize <= 0 {
		cacheSize = 1
	}
	cache, _ := lru.New[string, cachedRemoteStats](cacheSize)
	createdCache, _ := lru.New[string, cachedAccountCreatedAt](cacheSize)
	createdHostDown, _ := lru.New[string, time.Time](cacheSize)
	hostSlots, _ := lru.New[string, chan struct{}](cacheSize)
	return &RemoteStatsFetcher{client: client, cache: cache, createdCache: createdCache, createdHostDown: createdHostDown, fetchSlots: make(chan struct{}, maxRemoteStatsFetches), hostSlots: hostSlots}
}

// Fetch returns cached stats if available and fresh, otherwise fetches from
// the remote /api/users/show endpoint. Returns nil if the host or username is
// empty / malformed, or if the remote call fails / returns malformed payload.
//
// It also returns nil once ctx is done, while the fetch goes on and fills the
// cache for the next call. ctx で取得ごと打ち切ると、待ちきれなかった相手の値が
// いつまでもキャッシュに入らず、閲覧者が離れただけでも失敗として覚えてしまう。
func (f *RemoteStatsFetcher) Fetch(ctx context.Context, host, username string) *RemoteUserStats {
	if f == nil || host == "" || username == "" {
		return nil
	}
	if !isValidHost(host) {
		// host に / ? # @ space などが混入した URL injection 攻撃を防ぐ
		// (#943 review)。federation の webfinger 経由で sanitize されるはず
		// だが、念のため二重 check。
		return nil
	}
	// **連合を切った相手へは出さない。**
	//
	// この経路は `/api/users/show` (未認証) から呼ばれるので、`blockedHosts` に
	// 入れた相手や `federation: none` の構成でも、そのホストの利用者の
	// プロフィールが描画されるたびに `POST https://<host>/api/users/show` が
	// 出る。**defederate したはずの相手に「誰をいつ見たか」が漏れる。**
	if f.hostAllowed != nil && !f.hostAllowed(host) {
		return nil
	}
	key := host + "|" + username
	if entry, ok := f.cache.Get(key); ok {
		if time.Since(entry.fetched) < entry.ttl {
			return entry.stats
		}
		// expired entry は明示的に Remove して LRU の age 順序を更新しない。
		// (Get で hot 化しないようにする)。
		f.cache.Remove(key)
	}
	// 人ごとの負キャッシュだけだと、落ちているサーバーの利用者を開くたびに待つ。
	if f.hostIsDown(host) {
		return nil
	}
	// singleflight のキーに世代の番号を含める。捨てた後の呼び出しが、捨てる前に
	// 始まった取得に相乗りしないようにする。
	gen := f.currentGen()
	ch := f.group.DoChan(strconv.FormatUint(gen, 10)+"|"+key, func() (v any, err error) {
		// 要求の goroutine の外で動くので、panic は自分で受ける (放すとプロセスが
		// 落ちる)。
		defer func() {
			if r := recover(); r != nil {
				slog.Error("remoteStats: fetch panicked", "host", host, "panic", r)
				v, err = nil, nil
			}
		}()
		release, ok := f.acquireFetchSlot(host)
		if !ok {
			// 相手に聞いていないので、失敗として覚えない。
			return nil, nil
		}
		defer release()
		// 空きを待つあいだに、同じホストの別の人の取得で応答しないと分かることがある。
		if f.hostIsDown(host) {
			return nil, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), remoteStatsFetchTimeout)
		defer cancel()
		stats, unreachable := f.fetchRemote(fetchCtx, host, username)
		if unreachable {
			f.createdHostDown.Add(host, time.Now())
		}
		ttl := remoteStatsTTL
		if stats == nil {
			ttl = remoteStatsNegativeTTL
		}
		f.storeIfGen(gen, func() {
			f.cache.Add(key, cachedRemoteStats{stats: stats, fetched: time.Now(), ttl: ttl})
		})
		return stats, nil
	})
	select {
	case res := <-ch:
		stats, _ := res.Val.(*RemoteUserStats)
		return stats
	case <-ctx.Done():
		return nil
	}
}

// acquireFetchSlot waits up to remoteStatsFetchTimeout for a slot of host and
// one of the whole process. ok is false when none came free.
//
// ホストの枠を先に取る。逆にすると、遅いホストの空きを待つ取得が全体の枠を
// 握ったまま並び、ホストごとの上限が効かない。
func (f *RemoteStatsFetcher) acquireFetchSlot(host string) (release func(), ok bool) {
	hostSlots := make(chan struct{}, maxRemoteStatsFetchesPerHost)
	if prev, found, _ := f.hostSlots.PeekOrAdd(host, hostSlots); found {
		hostSlots = prev
		f.hostSlots.Get(host) // PeekOrAdd は使った順を更新しない
	}
	timer := time.NewTimer(remoteStatsFetchTimeout)
	defer timer.Stop()
	select {
	case hostSlots <- struct{}{}:
	case <-timer.C:
		return nil, false
	}
	select {
	case f.fetchSlots <- struct{}{}:
		return func() { <-f.fetchSlots; <-hostSlots }, true
	case <-timer.C:
		<-hostSlots
		return nil, false
	}
}

// hostIsDown reports whether host failed to answer within the last
// remoteCreatedAtHostDownTTL.
func (f *RemoteStatsFetcher) hostIsDown(host string) bool {
	downAt, ok := f.createdHostDown.Get(host)
	if !ok {
		return false
	}
	if time.Since(downAt) < remoteCreatedAtHostDownTTL {
		return true
	}
	f.createdHostDown.Remove(host)
	return false
}

// FetchAccountCreatedAt returns the account creation time (`createdAt`) of a
// local user of a Misskey-compatible server via its `/api/users/show` (#3465).
// It returns nil when the host or username is empty / malformed, the host is
// not allowed by the federation gate, or the remote call fails / returns no
// readable `createdAt`. Results are cached with the same positive / negative
// TTLs as Fetch.
//
// 呼び出し側 (AccountCreatedAtFiller) が保存済みのソフトウェア名で Misskey 系
// だと確かめてから呼ぶ前提で、Mastodon 系の API へは fallback しない。
func (f *RemoteStatsFetcher) FetchAccountCreatedAt(ctx context.Context, host, username string) *time.Time {
	if f == nil || host == "" || username == "" || !isValidHost(host) {
		return nil
	}
	// Fetch と同じく、連合を切った相手へは出さない。
	if f.hostAllowed != nil && !f.hostAllowed(host) {
		return nil
	}
	// 応答しなかったホストへは、しばらく誰の分も取りに行かない。人ごとの
	// 負キャッシュだけだと、Misskey を名乗る相手が知られている人の数だけ
	// フォローの処理を 5 秒ずつ待たせられる。
	if f.hostIsDown(host) {
		return nil
	}
	key := host + "|" + username
	if entry, ok := f.createdCache.Get(key); ok {
		if time.Since(entry.fetched) < entry.ttl {
			return entry.createdAt
		}
		f.createdCache.Remove(key)
	}
	gen := f.currentGen()
	v, _, _ := f.group.Do("createdAt|"+strconv.FormatUint(gen, 10)+"|"+key, func() (any, error) {
		createdAt, unreachable := f.fetchMisskeyCreatedAt(ctx, host, username)
		// 呼び出し側が取り消しただけなら、相手が応答しなかったとは言えない。
		if unreachable && !errors.Is(ctx.Err(), context.Canceled) {
			// 応答しなかったことは、捨てた後でも覚える (取得の間引きで、値ではない)。
			f.createdHostDown.Add(host, time.Now())
		}
		ttl := remoteStatsTTL
		if createdAt == nil {
			ttl = remoteStatsNegativeTTL
		}
		f.storeIfGen(gen, func() {
			f.createdCache.Add(key, cachedAccountCreatedAt{createdAt: createdAt, fetched: time.Now(), ttl: ttl})
		})
		return createdAt, nil
	})
	if createdAt, ok := v.(*time.Time); ok {
		return createdAt
	}
	return nil
}

// currentGen returns the drop generation to pass to storeIfGen.
func (f *RemoteStatsFetcher) currentGen() uint64 {
	f.dropMu.Lock()
	defer f.dropMu.Unlock()
	return f.gen
}

// storeIfGen runs store unless the caches were dropped since gen was read.
func (f *RemoteStatsFetcher) storeIfGen(gen uint64, store func()) {
	f.dropMu.Lock()
	defer f.dropMu.Unlock()
	if f.gen == gen {
		store()
	}
}

// DropLocal drops the stats and the account creation times held by this
// process (#3776). The hosts that did not answer (createdHostDown) are kept:
// they throttle the fetches, they are not values. 他のプロセスへは伝えない。
//
// createdHostDown を捨てると、応答しない相手に、フォローの処理が 5 秒ずつ
// 待たされる守りが外れる。
func (f *RemoteStatsFetcher) DropLocal() {
	f.dropMu.Lock()
	defer f.dropMu.Unlock()
	f.gen++
	f.cache.Purge()
	f.createdCache.Purge()
}

// fetchMisskeyCreatedAt reads `createdAt` from `/api/users/show`.
//
// 返ってきた人の username が頼んだ人と違うなら採らない (別の人の作成日時を
// 保存しないため)。Misskey の username の照合は大文字小文字を区別しない。
func (f *RemoteStatsFetcher) fetchMisskeyCreatedAt(ctx context.Context, host, username string) (createdAt *time.Time, unreachable bool) {
	var payload struct {
		Username  string `json:"username"`
		CreatedAt string `json:"createdAt"`
	}
	ok, unreachable := f.postMisskeyUsersShow(ctx, host, username, &payload)
	if !ok {
		return nil, unreachable
	}
	if !strings.EqualFold(payload.Username, username) {
		return nil, false
	}
	t, err := time.Parse(time.RFC3339Nano, payload.CreatedAt)
	if err != nil {
		return nil, false
	}
	return &t, false
}

// isValidHost checks that host is a plain hostname (optionally with port) and
// does not contain URL-meaningful characters. Reject `/`, `?`, `#`, `@`, ` `
// 等が混入した host で URL を組むと別 path / 別 host が叩かれて SSRF / spoof
// になるため、url.Parse 経由で host parse 結果が input と一致することを確認する。
func isValidHost(host string) bool {
	if host == "" {
		return false
	}
	parsed, err := url.Parse("https://" + host + "/")
	if err != nil {
		return false
	}
	// Host は parser が optional port 込みで保持。input host 全体が parser
	// の Host と一致しない場合 (= path / query / userinfo が混入していた場合) は reject。
	return parsed.Host == host && parsed.Path == "/"
}

// fetchRemote retrieves public stats for a remote user via a fallback chain:
//  1. Misskey-compat: POST `/api/users/show` with `{username, host:null}`
//  2. Mastodon-compat: GET `/api/v1/accounts/lookup?acct=<username>`
//
// 各経路は 4xx/404/parse-fail で nil を返し、次の fallback に進む。全経路
// 失敗時は nil で local 観測値 fallback (#1154)。**接続できない・時間切れのときは
// 次へ進まない** (#4557)。同じホストへの 2 本目も同じだけ待つことになる。本 fetcher は mk-go 独自
// 拡張 (#943) なので upstream Misskey TS に対応 endpoint なく、
// Mastodon 系 instance (= Mastodon / Pleroma / Akkoma / Iceshrimp 等)
// との相互運用は本 chain で確保する。
//
// 将来拡張: 3rd fallback として ActivityPub actor の `outbox.totalItems` /
// `followers.totalItems` / `following.totalItems` を採用すれば、本 chain で
// 拾えない fediverse 実装も覆える (= universal だが追加 3 round-trip 必要)。
// 本 PR scope 外、需要が出たら別 issue で扱う。
func (f *RemoteStatsFetcher) fetchRemote(ctx context.Context, host, username string) (stats *RemoteUserStats, unreachable bool) {
	stats, unreachable = f.fetchMisskey(ctx, host, username)
	if stats != nil || unreachable {
		return stats, unreachable
	}
	return f.fetchMastodon(ctx, host, username), false
}

// postMisskeyUsersShow calls the Misskey-compat `/api/users/show` endpoint and
// decodes a 200 response into payload. ok reports whether that succeeded;
// unreachable reports that the host did not answer in time or the connection
// failed (as opposed to an HTTP error status or an unreadable body).
// `{username, host:null}` で origin instance のローカル user lookup を要求する
// shape は upstream Misskey TS の paramDef と一致。
func (f *RemoteStatsFetcher) postMisskeyUsersShow(ctx context.Context, host, username string, payload any) (ok, unreachable bool) {
	endpoint := fmt.Sprintf("https://%s/api/users/show", host)
	body, _ := json.Marshal(map[string]any{
		"username": username,
		"host":     nil,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if f.userAgent != "" {
		req.Header.Set("User-Agent", f.userAgent)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		slog.Debug("remoteStats: misskey fetch failed", "host", host, "username", username, "err", err)
		return false, true
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	limited := io.LimitReader(resp.Body, 1<<20)
	if err := json.NewDecoder(limited).Decode(payload); err != nil {
		// ヘッダーだけ返して本文を止める相手も、待たされる点では応答しない
		// 相手と同じなので、時間切れは unreachable に数える。
		return false, isTimeout(err)
	}
	return true, false
}

// isTimeout reports whether err is a deadline / timeout error.
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// fetchMisskey reads the public counts from the Misskey-compat
// `/api/users/show` endpoint. unreachable is as in postMisskeyUsersShow.
func (f *RemoteStatsFetcher) fetchMisskey(ctx context.Context, host, username string) (stats *RemoteUserStats, unreachable bool) {
	var payload struct {
		NotesCount     *int `json:"notesCount"`
		FollowersCount *int `json:"followersCount"`
		FollowingCount *int `json:"followingCount"`
	}
	if ok, unreachable := f.postMisskeyUsersShow(ctx, host, username, &payload); !ok {
		return nil, unreachable
	}
	if payload.NotesCount == nil && payload.FollowersCount == nil && payload.FollowingCount == nil {
		return nil, false
	}
	stats = &RemoteUserStats{}
	if payload.NotesCount != nil {
		stats.NotesCount = *payload.NotesCount
	}
	if payload.FollowersCount != nil {
		stats.FollowersCount = *payload.FollowersCount
	}
	if payload.FollowingCount != nil {
		stats.FollowingCount = *payload.FollowingCount
	}
	return stats, false
}

// fetchMastodon calls the Mastodon-compat `/api/v1/accounts/lookup` endpoint.
// `?acct=<username>` で local account の数値統計を取得する (= 同一 host の
// local user lookup なので host suffix 不要)。Pleroma / Akkoma / Iceshrimp
// 等の Mastodon API 互換実装でも動作する (#1154)。
//
// response field mapping (Mastodon → mk-go):
//   - statuses_count   → NotesCount
//   - followers_count  → FollowersCount
//   - following_count  → FollowingCount
func (f *RemoteStatsFetcher) fetchMastodon(ctx context.Context, host, username string) *RemoteUserStats {
	endpoint := fmt.Sprintf("https://%s/api/v1/accounts/lookup?acct=%s", host, url.QueryEscape(username))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	if f.userAgent != "" {
		req.Header.Set("User-Agent", f.userAgent)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		slog.Debug("remoteStats: mastodon fetch failed", "host", host, "username", username, "err", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	limited := io.LimitReader(resp.Body, 1<<20)
	var payload struct {
		StatusesCount  *int `json:"statuses_count"`
		FollowersCount *int `json:"followers_count"`
		FollowingCount *int `json:"following_count"`
	}
	if err := json.NewDecoder(limited).Decode(&payload); err != nil {
		return nil
	}
	if payload.StatusesCount == nil && payload.FollowersCount == nil && payload.FollowingCount == nil {
		return nil
	}
	stats := &RemoteUserStats{}
	if payload.StatusesCount != nil {
		stats.NotesCount = *payload.StatusesCount
	}
	if payload.FollowersCount != nil {
		stats.FollowersCount = *payload.FollowersCount
	}
	if payload.FollowingCount != nil {
		stats.FollowingCount = *payload.FollowingCount
	}
	return stats
}
