package urlpreview

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/misc/keyword"
	"github.com/elythia-network/elythia/internal/misc/remoteurl"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"golang.org/x/net/html/charset"
	"golang.org/x/sync/singleflight"
)

var (
	ErrDisabled    = errors.New("urlpreview: feature disabled")
	ErrTooLarge    = errors.New("urlpreview: content too large")
	ErrFetchFailed = errors.New("urlpreview: fetch failed")
	// ErrPrivateIP is returned when the target host resolves to a private /
	// reserved IP. 互換性のため公開していた sentinel は維持しつつ、実体は
	// safehttp.ErrSSRFBlocked と同じ値にして AP / mediaproxy と統一する
	// (#638)。
	ErrPrivateIP = safehttp.ErrSSRFBlocked
)

// Cache bounds.
//
// **件数と 1 件の大きさに上限のあるプロセス内のキャッシュにする。** 以前は Redis に URL ごとの
// キーを 24 時間置いており、`/url` は認証も rate limit も無いので、クエリを
// 変えた URL を投げ続けるだけで Redis (キュー・rate limit・タイムラインと同居)
// のメモリを無制限に増やせた。upstream も MemoryKVCache (1 時間) のプロセス内
// キャッシュで、件数で有界。
const (
	cacheSize = 1000
	cacheTTL  = time.Hour
	// failureTTL は失敗を覚える長さ。直した相手をすぐ取り直せるよう短くする。
	failureTTL = time.Minute
)

// Config holds URL preview settings read from Meta.
type Config struct {
	Enabled              bool
	AllowRedirect        bool
	TimeoutMs            int
	MaxContentLength     int64
	RequireContentLength bool
	SummaryProxyURL      string
	UserAgent            string
}

// Fetcher fetches and parses URL previews with caching and SSRF protection.
type Fetcher struct {
	cfg         Config
	client      *http.Client
	proxyClient *http.Client
	// cache はポインタで持つ。forRequest がリクエストごとに Fetcher を複製するので、
	// 値で持つと mutex と世代の番号が複製されて、DropLocal が複製に届かない (#3776)。
	cache *previewCache

	// cfgProvider returns the current settings (meta). 管理画面で変えた値
	// (有効/無効、リダイレクト、上限、timeout、summaryProxy) を再起動なしで
	// 効かせる。nil なら NewFetcher に渡した Config を使い続ける (テスト用)。
	cfgProvider func() (Config, error)

	// sensitiveList は meta.urlPreviewSensitiveList を返す provider
	// (upstream 2026.7.0 #17635)。admin が随時変更するため、起動時
	// snapshot の Config ではなく都度評価する (metaRepo は cached なので
	// per-request コストは無視できる)。nil なら keyword 上書きを skip。
	sensitiveList func() []string
}

// SetSensitiveListProvider wires the live meta.urlPreviewSensitiveList
// source used to force Sensitive=true on keyword-matching preview URLs.
func (f *Fetcher) SetSensitiveListProvider(p func() []string) {
	f.sensitiveList = p
}

// SetHTTPClient replaces the HTTP client (for tests that need to bypass
// the SSRF dialer or use a custom transport).
func (f *Fetcher) SetHTTPClient(c *http.Client) {
	f.client = c
}

// SetTransport replaces the transport under the preview client, keeping
// the timeout and redirect policy built from the settings. The transport
// must apply the same SSRF guard (safehttp.NewSSRFSafeTransport).
//
// サーバーは外向き全体で 1 つの Transport を共有して、同じ相手への接続を
// 使い回す (#3591)。設定を毎回読む構成では forRequest もこの Transport を引き継ぐ。
func (f *Fetcher) SetTransport(rt http.RoundTripper) {
	f.client = newPreviewClient(f.cfg, rt)
}

// SetConfigProvider makes the fetcher read its settings on every request.
func (f *Fetcher) SetConfigProvider(p func() (Config, error)) {
	f.cfgProvider = p
}

// forRequest returns the fetcher to use for one request: f itself, or a copy
// carrying the current settings and HTTP clients built from them.
//
// transport (SSRF guard と proxy) は共有し、timeout と redirect の扱いだけを
// 設定から組み直す。
func (f *Fetcher) forRequest() (*Fetcher, error) {
	if f.cfgProvider == nil {
		return f, nil
	}
	cfg, err := f.cfgProvider()
	if err != nil {
		return nil, fmt.Errorf("%w: read settings: %v", ErrFetchFailed, err)
	}
	g := *f
	g.cfg = cfg
	g.client = newPreviewClient(cfg, f.client.Transport)
	g.proxyClient = &http.Client{Timeout: previewTimeout(cfg)}
	return &g, nil
}

func previewTimeout(cfg Config) time.Duration {
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return timeout
}

func newPreviewClient(cfg Config, transport http.RoundTripper) *http.Client {
	client := &http.Client{
		Timeout:   previewTimeout(cfg),
		Transport: transport,
	}
	if !cfg.AllowRedirect {
		client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return client
}

// NewFetcher creates a URL preview Fetcher.
//
// allowedPrivateNetworks は SSRF guard で例外的に許可する CIDR (config の
// allowedPrivateNetworks をそのまま渡す)。transportOpts は forward proxy /
// outgoing address / address family などの outbound 設定で、AP fetch や
// media proxy と挙動を揃えるため `safehttp.WithProxy(...)` などを渡す
// (#638)。
func NewFetcher(cfg Config, allowedPrivateNetworks []string, transportOpts ...safehttp.Option) *Fetcher {
	return &Fetcher{
		cfg:    cfg,
		client: newPreviewClient(cfg, safehttp.NewSSRFSafeTransport(allowedPrivateNetworks, transportOpts...)),
		// proxyClient は管理者が設定した summalyProxy への呼び出し用。
		// operator-trusted endpoint (社内 summaly や localhost に立てた
		// proxy) を指定するケースがあるため SSRF guard は適用しない。
		// ここに forward proxy を掛けると 127.0.0.1 への内向き呼び出しまで
		// proxy 経由になって壊れるので、明示的に裸の Client を使う。
		proxyClient: &http.Client{Timeout: previewTimeout(cfg)},
		cache: &previewCache{
			lru:    expirable.NewLRU[string, []byte](cacheSize, nil, cacheTTL),
			failed: expirable.NewLRU[string, error](cacheSize, nil, failureTTL),
		},
	}
}

// previewCache holds the previews of one Fetcher and every copy forRequest
// makes of it.
type previewCache struct {
	mu  sync.Mutex
	lru *expirable.LRU[string, []byte]
	// failed は取れなかった URL (#4590)。値は failureKind の番兵のエラーだけで、
	// 相手や利用者が決める長さの文字列を持たない。
	failed *expirable.LRU[string, error]
	// flights は同じ URL の実行中の取得をまとめる。鍵に gen を入れるので、
	// DropLocal の後に来た要求は、捨てる前に始まった取得に相乗りしない。
	flights singleflight.Group
	// gen は DropLocal で進める世代の番号 (#3776)。取得はロックの外で走るので、
	// 捨てる前に始めた取得の結果を、捨てた後に積まないために使う。
	gen uint64
}

// get returns the cached preview for key, and the generation to pass to add
// and addFailure when it is missing.
func (c *previewCache) get(key string) (data []byte, gen uint64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok = c.lru.Get(key)
	return data, c.gen, ok
}

// failure returns the remembered failure for key, or nil.
func (c *previewCache) failure(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err, _ := c.failed.Get(key)
	return err
}

// addFailure remembers that key could not be fetched, unless the cache was
// dropped since gen was read.
func (c *previewCache) addFailure(key string, err error, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen {
		c.failed.Add(key, failureKind(err))
	}
}

// failureKind returns the package's error value err wraps.
func failureKind(err error) error {
	for _, kind := range []error{ErrPrivateIP, ErrTooLarge} {
		if errors.Is(err, kind) {
			return kind
		}
	}
	return ErrFetchFailed
}

// add stores data unless the cache was dropped since gen was read.
func (c *previewCache) add(key string, data []byte, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// **大きい 1 件は積まない。** 欄ごとの上限 (ParseHTML / clipProxyResult) が
	// あるので普通は届かない。欄が増えたときに上限を付け忘れても、キャッシュの
	// 大きさが件数 × この値で頭打ちになるようにしてある。
	if c.gen == gen && len(data) <= maxCachedPreviewBytes {
		c.lru.Add(key, data)
	}
}

// maxCachedPreviewBytes is the largest encoded preview the cache keeps.
const maxCachedPreviewBytes = 64 << 10

// DropLocal drops the previews held by this process (#3776). 他のプロセスへは
// 伝えない。
//
// 取得の条件 (redirect の可否、本文の上限など) は meta の設定で決まるが、
// metaUpdated では捨てていない (以前からの挙動)。ここで捨てるのは、一覧から
// 全部を捨てるときだけ。
func (f *Fetcher) DropLocal() {
	f.cache.mu.Lock()
	defer f.cache.mu.Unlock()
	f.cache.gen++
	f.cache.lru.Purge()
	f.cache.failed.Purge()
}

// Fetch returns the URL preview, using the in-process cache when available.
// Concurrent calls for one URL share a single fetch, and a failure is
// remembered for failureTTL. The caller owns the returned Result.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) (*Result, error) {
	f, err := f.forRequest()
	if err != nil {
		return nil, err
	}
	if !f.cfg.Enabled {
		return nil, ErrDisabled
	}

	// 外部の summarizer proxy を通した結果は、直接取った結果と鍵を分ける。
	// 設定を変えたときに、もう一方の経路の結果を返さないため。
	cacheKey := hashURL(rawURL)
	if f.cfg.SummaryProxyURL != "" {
		cacheKey = hashURL(f.cfg.SummaryProxyURL + "\n" + rawURL)
	}
	// 世代の番号は取得の前に読む。取得の途中で捨てられたら、取った値は積まない。
	data, gen, ok := f.cache.get(cacheKey)
	if !ok {
		if err := f.cache.failure(cacheKey); err != nil {
			return nil, err
		}
		if data, err = f.fetchShared(ctx, rawURL, cacheKey, gen); err != nil {
			return nil, err
		}
	}

	// JSON から毎回作るので、返した値を呼び出し元が書き換えても、ほかの要求には
	// 影響しない。
	var result Result
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("%w: decode preview: %v", ErrFetchFailed, err)
	}
	if err := validateResultSchemes(&result); err != nil {
		return nil, err
	}
	// sensitive の上書きはキャッシュの後に評価する (upstream と同じく、リストの
	// 変更がキャッシュ済みの結果にもすぐ反映される)。
	f.applySensitiveList(&result)
	return &result, nil
}

// fetchShared fetches rawURL and stores the outcome under cacheKey, joining a
// fetch of the same key that is already running. It returns the preview as
// JSON.
//
// 取得は呼び出し元の ctx から切り離す (#4590)。先に来た要求が切れても、相乗り
// している要求の分まで止めないため。長さは HTTP クライアントの timeout で
// 抑えられる。待つ側は自分の ctx が切れたら先に戻る。
func (f *Fetcher) fetchShared(ctx context.Context, rawURL, cacheKey string, gen uint64) ([]byte, error) {
	flightKey := strconv.FormatUint(gen, 10) + ":" + cacheKey
	ch := f.cache.flights.DoChan(flightKey, func() (any, error) {
		// 前の取得が終わった直後に来た要求は、もう一度取らずにその結果を使う。
		if data, _, ok := f.cache.get(cacheKey); ok {
			return data, nil
		}
		if err := f.cache.failure(cacheKey); err != nil {
			return nil, err
		}
		data, err := f.fetchPreview(context.WithoutCancel(ctx), rawURL)
		if err != nil {
			f.cache.addFailure(cacheKey, err, gen)
			return nil, err
		}
		f.cache.add(cacheKey, data, gen)
		return data, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]byte), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %v", ErrFetchFailed, ctx.Err())
	}
}

// fetchPreview fetches one preview, directly or through the summary proxy, and
// returns it as JSON. The keyword-based sensitive flag is not applied yet.
func (f *Fetcher) fetchPreview(ctx context.Context, rawURL string) (data []byte, err error) {
	// 要求の goroutine の外で走るので、panic を echo の Recover が拾えず、
	// そのままだとプロセスごと落ちる。
	defer func() {
		if r := recover(); r != nil {
			slog.Error("urlpreview: プレビューの取得でpanicしました", "panic", r, "stack", string(debug.Stack()))
			data, err = nil, fmt.Errorf("%w: panic", ErrFetchFailed)
		}
	}()

	fetch := f.fetchAndParse
	if f.cfg.SummaryProxyURL != "" {
		fetch = f.fetchViaProxy
	}
	result, err := fetch(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	// upstream は直接の取得と proxy の両方の結果を確かめる。proxy は
	// operator-trusted だが、応答の中身までは信頼しない (javascript: 等の scheme が
	// frontend の href / iframe に流れる)。
	if err := validateResultSchemes(result); err != nil {
		return nil, err
	}
	data, err = json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("%w: encode preview: %v", ErrFetchFailed, err)
	}
	return data, nil
}

// applySensitiveList forces Sensitive=true when the preview URL matches
// meta.urlPreviewSensitiveList keywords (upstream UrlPreviewService)。
func (f *Fetcher) applySensitiveList(result *Result) {
	if result == nil || result.Sensitive || f.sensitiveList == nil {
		return
	}
	if keyword.IsKeyWordIncluded(result.URL, f.sensitiveList()) {
		result.Sensitive = true
	}
}

// validateResultSchemes rejects previews whose resolved url / player.url is
// not http(s) (upstream 2026.7.0 は cache 前に unsupported schema を弾く)、
// および非 http(s) の thumbnail / icon を落とす。
//
// upstream は thumbnail / icon を無条件に mediaProxy URL へ書き換えるので
// 非 http(s) 値がクライアントに出ることが構造上ありえないが、mk-go の
// `(*entity.Packer).ProxyMediaURL` は host を持たない URL (`javascript:…` / `data:…`) を
// proxy 対象外として素通しするため、ここで落とす必要がある。
func validateResultSchemes(result *Result) error {
	if !isHTTPScheme(result.URL) {
		return fmt.Errorf("%w: unsupported schema in result url", ErrFetchFailed)
	}
	if result.Player.URL != nil && *result.Player.URL != "" && !isHTTPScheme(*result.Player.URL) {
		return fmt.Errorf("%w: unsupported schema in player url", ErrFetchFailed)
	}
	// scheme が http(s) でも host を持たない player の URL (`https:///…` など) は、
	// preview 全体は落とさずに player だけを捨てる。
	if result.Player.URL != nil && *result.Player.URL != "" && !hasHTTPHost(*result.Player.URL) {
		result.Player = PlayerResult{Allow: []string{}}
	}
	// thumbnail / icon は preview 全体を落とすほどではないので、値だけ捨てる
	// (upstream も画像が壊れているだけで preview 自体は返す)。
	dropMalformedMedia(&result.Thumbnail)
	dropMalformedMedia(&result.Icon)
	// activityPub も取得元が決める URL で、クライアントがリンクに使いうる。
	// http(s) で host を持つ絶対 URL でなければ値だけ捨てる。
	if result.ActivityPub != nil && !hasHTTPHost(*result.ActivityPub) {
		result.ActivityPub = nil
	}
	return nil
}

// dropMalformedMedia replaces an optional image URL with its remoteurl.Media
// form, or clears it when the value is not an absolute http(s) URL with a host.
//
// 画面ではメディアプロキシで包んでから img の src に入れるが、プロキシは host を
// 持つ絶対 URL しか包まない。scheme の接頭辞だけを見ると `https:///…` が通り、
// 相対参照を解決しても host が空のまま包まれずに出てしまう。
func dropMalformedMedia(field **string) {
	if *field == nil || **field == "" {
		return
	}
	clean, ok := remoteurl.Media(**field)
	if !ok {
		*field = nil
		return
	}
	*field = &clean
}

// hasHTTPHost reports whether raw parses as an http(s) URL with a host.
func hasHTTPHost(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// isHTTPScheme reports whether the URL uses http(s)。
//
// upstream (`UrlPreviewService.ts`) は生文字列の case-sensitive な
// `startsWith('http://')` で判定するが、URL scheme は RFC 3986 上
// case-insensitive なので `HTTP://…` を返す summaly proxy / ページを
// 誤って弾かないよう mk-go は大文字小文字を無視する。許可方向の乖離で
// (upstream が弾くものを mk-go は通す)、非 http(s) の遮断力は同じ。
func isHTTPScheme(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func (f *Fetcher) fetchAndParse(ctx context.Context, rawURL string) (*Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetchFailed, err)
	}
	ua := f.cfg.UserAgent
	if ua == "" {
		ua = "Misskey URL Preview"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "text/html,*/*;q=0.5")
	// gzip は自分で頼んで自分で伸長する (decodedBody)。http.Transport に任せると、
	// 伸長した応答から Content-Length を落とすので、相手が付けていても無いのと
	// 区別できず、下の 2 つの検査が gzip のページで働かない (#4581)。
	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, ErrPrivateIP) {
			return nil, ErrPrivateIP
		}
		return nil, fmt.Errorf("%w: %v", ErrFetchFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: status %d", ErrFetchFailed, resp.StatusCode)
	}

	// Content-Lengthチェック
	if f.cfg.RequireContentLength {
		cl := resp.Header.Get("Content-Length")
		if cl == "" {
			return nil, ErrTooLarge
		}
	}
	if f.cfg.MaxContentLength > 0 {
		if cl, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && cl > f.cfg.MaxContentLength {
			return nil, ErrTooLarge
		}
	}

	// HTMLのみ解析する。それ以外はURLだけ返す。
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/html") && !strings.Contains(ct, "application/xhtml") {
		return &Result{URL: rawURL, Player: PlayerResult{Allow: []string{}}}, nil
	}

	// charset.NewReader が Content-Type の charset と HTML <meta charset> を
	// 自動判定して UTF-8 に正規化する。Shift_JIS / EUC-JP / ISO-2022-JP の
	// 日本語ページで title / description が文字化けする drift を解消 (#942)。
	decoded, err := decodedBody(resp)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetchFailed, err)
	}
	// 上限は伸長した後の大きさに掛ける。
	limited := io.LimitReader(decoded, f.cfg.MaxContentLength)
	body, err := charset.NewReader(limited, ct)
	if err != nil {
		// charset 判定不能 / unsupported encoding は raw bytes でフォールバック。
		// ParseHTML は UTF-8 仮定だが、ASCII / UTF-8 互換ページなら問題なく動く。
		body = limited
	}
	result := ParseHTML(body, rawURL)

	// oEmbed discovery: HTML 中に <link rel="alternate" type=
	// "application/json+oembed"> があれば追加で fetch して PlayerResult を
	// 埋める (#639)。失敗は preview 全体を壊さない (best-effort)。
	if result.oEmbedURL != "" {
		if player, err := f.fetchOEmbed(ctx, result.oEmbedURL); err == nil {
			result.Player = player
		}
	}
	return result, nil
}

// decodedBody returns the body of resp with gzip undone. The caller bounds the
// size.
func decodedBody(resp *http.Response) (io.Reader, error) {
	if !strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		return resp.Body, nil
	}
	zr, err := gzip.NewReader(resp.Body)
	if errors.Is(err, io.EOF) {
		// 本文が空。gzip のヘッダも無いので、空のページとして読む。
		return http.NoBody, nil
	}
	if err != nil {
		return nil, err
	}
	return zr, nil
}

// fetchViaProxy delegates to an external summarizer service.
//
// proxyは管理者が設定した信頼済みURLなのでSSRFチェックを適用しないが、
// rawURLはクエリパラメータとして安全にエスケープする。
func (f *Fetcher) fetchViaProxy(ctx context.Context, rawURL string) (*Result, error) {
	proxyURL := f.cfg.SummaryProxyURL + "?url=" + url.QueryEscape(rawURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxyURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetchFailed, err)
	}
	resp, err := f.proxyClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetchFailed, err)
	}
	defer resp.Body.Close()

	// proxy は管理者が選んだものでも、応答の大きさまでは信頼しない。upstream の
	// getJson と同じ 256KiB で打ち切り、超えたら失敗にする。
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProxyResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read proxy response: %v", ErrFetchFailed, err)
	}
	if len(body) > maxProxyResponseBytes {
		return nil, fmt.Errorf("%w: proxy response exceeds %d bytes", ErrFetchFailed, maxProxyResponseBytes)
	}
	var result Result
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("%w: parse proxy response: %v", ErrFetchFailed, err)
	}
	clipProxyResult(&result, rawURL)
	return &result, nil
}

// maxProxyResponseBytes bounds the summary proxy response (upstream getJson's size).
const maxProxyResponseBytes = 256 * 1024

// clipProxyResult applies the same length limits as ParseHTML to a result
// returned by the summary proxy.
//
// 直接取得した結果は ParseHTML が切るので、proxy の経路だけ長さが無制限に
// なっていた。どちらの経路でも同じ形の応答を返すよう、同じ上限を掛ける。
// url が長すぎるときは、ParseHTML が og:url を捨てるときと同じく、要求された
// URL に戻す (`/url` は 2048 バイトより長い URL も受け付けるので、失敗にしない)。
// 空の URL を nil にするのも、ParseHTML と同じ扱い。summaly は activityPub を
// link の href のまま返すので、ParseHTML と同じく絶対 URL へ直す。基準は
// (要求された URL に戻した後の) url。
func clipProxyResult(r *Result, rawURL string) {
	clipString := func(field **string, n int) {
		if *field == nil {
			return
		}
		v := clipRunes(**field, n)
		*field = &v
	}
	clipString(&r.Title, maxTitleRunes)
	clipString(&r.Description, maxDescriptionRunes)
	clipString(&r.Sitename, maxSitenameRunes)
	if r.URL != "" && clipURL(r.URL) == "" {
		r.URL = rawURL
	}
	if r.ActivityPub != nil {
		base, _ := url.Parse(r.URL)
		if ap := resolveURL(base, *r.ActivityPub); ap != "" {
			r.ActivityPub = &ap
		} else {
			r.ActivityPub = nil
		}
	}
	for _, field := range []**string{&r.Thumbnail, &r.Icon} {
		if *field != nil && clipURL(**field) == "" {
			*field = nil
		}
	}
	// 空の URL も、長すぎる URL と同じく player なしにする (ほかの URL の欄と同じ)。
	if r.Player.URL != nil && clipURL(*r.Player.URL) == "" {
		r.Player = PlayerResult{Allow: []string{}}
	}
	// allow は、直接の取得 (extractAllow) と同じ語だけを、重複なしで通す。
	// proxy の応答の中身までは信頼しない。
	allow := []string{}
	for _, name := range r.Player.Allow {
		if _, ok := playerAllowlist[strings.ToLower(name)]; ok {
			allow = appendUnique(allow, strings.ToLower(name))
		}
	}
	r.Player.Allow = allow
}

func hashURL(u string) string {
	h := sha256.Sum256([]byte(u))
	return hex.EncodeToString(h[:])
}
