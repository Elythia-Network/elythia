package safehttp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

// proxyRetryAfter is how long a forward proxy is skipped after a connection
// to it failed, before it is tried again.
//
// 設定のキーにはしない (#4291)。短いと止まったプロキシへの接続の待ち (dialer の
// 10 秒) を何度も踏み、長いと戻ったプロキシを使い始めるのが遅れる。宛先の検査の
// キャッシュ (proxyCheckTTL) と同じ 30 秒にした。
const proxyRetryAfter = 30 * time.Second

// errNoProxyLeft is returned by Transport.Proxy when every configured proxy
// has already been tried for the request. It must never turn into a direct
// connection.
var errNoProxyLeft = errors.New("safehttp: every forward proxy has been tried for this request")

// proxyEndpoint is one configured forward proxy.
type proxyEndpoint struct {
	url *url.URL
	// addr は net/http が DialContext に渡す形 (proxyDialAddr)。
	addr string
}

// proxyDialAddr returns the address net/http dials for proxy u: the same
// rule as net/http's canonicalAddr (the host as IDNA ASCII, the scheme's
// default port when the URL has none).
//
// **net/http と 1 文字でも違うと endpointByAddr が外れ**、プロキシへの接続が宛先の
// SSRF の検査に回って (loopback や LAN のプロキシなら) 拒否され、毎回送り直される。
// ASCII の host は小文字にしない (net/http もしない)。
func proxyDialAddr(u *url.URL) string {
	host := u.Hostname()
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			if v, err := idna.Lookup.ToASCII(host); err == nil {
				host = v
			}
			break
		}
	}
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
	}
	return net.JoinHostPort(host, port)
}

// proxyHealth is what the pool remembers about one proxy address.
type proxyHealth struct {
	// down は「止まったとみなしている」。つながるまで立てたままにし、試し直して
	// 失敗しても warn を出し直さない (ログは止まったときと戻ったときの 1 行ずつ)。
	//
	// 判断に使うのは TCP の接続の成否だけ。https のプロキシとの TLS の握手の失敗
	// では止まったとみなさない (#4291 のレビュー)。握手の成否を TCP と分けて
	// 扱うと、期限切れや取り消しの要求、握手より前に張った接続で戻すかどうかの
	// 判断が要り、誤って戻す経路が増える。握手が失敗し続けるプロキシは、毎回その
	// 失敗を待ってから次へ送り直す (docs に制限として書いている)。
	down bool
	// downAt は止まったとみなした時刻。これより前に始めた接続が後から成功しても
	// 戻さない (並んで張っていた接続の 1 本が通っただけで、揺れて見えるため)。
	downAt time.Time
	// retryAt を過ぎたら試す対象に戻す。
	retryAt time.Time
}

// proxyPool picks the forward proxy for each request and tracks which ones
// are unreachable.
//
// 選び方は一覧の順で、止まったとみなしていない最初のもの。全部止まっていても
// **直接はつながない** — 一番早く試し直す予定のものを返す (要求は今と同じく
// プロキシへの接続で失敗する)。プロキシが 1 つの設定では、止まっていても常に
// それを返すので、`proxy` だけの設定は以前と同じ動きになる。
type proxyPool struct {
	endpoints []proxyEndpoint
	now       func() time.Time
	logger    *slog.Logger

	mu     sync.Mutex
	health map[string]*proxyHealth
}

// newProxyPool parses rawURLs into a pool. Entries that cannot be parsed are
// skipped (internal/config rejects them at startup); nil is returned when no
// entry is usable. Of entries with the same dial address, only the first is
// kept.
func newProxyPool(rawURLs []string, now func() time.Time, logger *slog.Logger) *proxyPool {
	if logger == nil {
		logger = slog.Default()
	}
	var eps []proxyEndpoint
	seen := proxyAddrSet{}
	for _, raw := range rawURLs {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		if seen.skip(raw, logger) {
			continue
		}
		eps = append(eps, proxyEndpoint{url: u, addr: proxyDialAddr(u)})
	}
	if len(eps) == 0 {
		return nil
	}
	if now == nil {
		now = time.Now
	}
	return &proxyPool{endpoints: eps, now: now, logger: logger, health: make(map[string]*proxyHealth)}
}

// proxyAddrSet remembers the dial addresses of the proxies already listed.
//
// 接続を開くときは dial のアドレスで proxy を見分ける (endpointByAddr) ので、同じ
// アドレスを別の scheme で書くと (1 つの port で http と socks5 を話す proxy など)、
// TLS を張るかや CONNECT を書き換えるかを取り違える。最初のものだけを使う (#4509)。
// NewRoutes も中継の位置を数える前に同じ判定で捨てる (数えた後で捨てると、中継の
// 位置がずれる)。
type proxyAddrSet map[string]bool

// skip reports whether raw has the dial address of a proxy listed before, and
// remembers it otherwise. Entries that cannot be parsed are not skipped here
// (newProxyPool skips them).
func (s proxyAddrSet) skip(raw string, logger *slog.Logger) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	addr := proxyDialAddr(u)
	if s[addr] {
		// URL は認証情報を含みうるので、アドレスだけを出す (markDown と同じ)。
		logger.Warn("safehttp: proxy with the same address as an earlier one is ignored", slog.String("proxy", addr))
		return true
	}
	s[addr] = true
	return false
}

// pick returns the index of the proxy to use, skipping the ones att has
// excluded. It returns -1 only when every proxy is excluded.
func (p *proxyPool) pick(att *proxyAttempt) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.usableLocked(att); i >= 0 {
		return i
	}
	// 全部止まっていて期限前: 直接つながず、一番早く試し直す予定のものを返す。
	// 期限は延ばさない (試し直しの予約ではない)。
	fallback := -1
	var fallbackAt time.Time
	for i, ep := range p.endpoints {
		if att.excluded(i) {
			continue
		}
		if h := p.health[ep.addr]; fallback < 0 || h.retryAt.Before(fallbackAt) {
			fallback, fallbackAt = i, h.retryAt
		}
	}
	return fallback
}

// reserve picks, for a resend, the first proxy att has not excluded that is
// usable now (not down, or due to be tried again), and pins att to it. It
// reports false when there is none: the request is not sent again.
//
// 使えるかの判断と試し直しの予約 (期限を延ばす) を、同じロックの中で行う。
// 分けると、判断の後に別の要求が期限を延ばし、期限前の止まったものへ送り直す
// ことになる。
func (p *proxyPool) reserve(att *proxyAttempt) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.usableLocked(att)
	if i < 0 {
		return false
	}
	att.pin(i)
	return true
}

// usableLocked returns the first proxy att has not excluded that is not
// down, or is due to be tried again (that retry is then claimed), or -1.
func (p *proxyPool) usableLocked(att *proxyAttempt) int {
	now := p.now()
	for i := range p.endpoints {
		if p.usableAtLocked(att, i, now) {
			return i
		}
	}
	return -1
}

// usableAtLocked reports whether proxy i is not excluded by att and is not
// down, or is due to be tried again (that retry is then claimed).
func (p *proxyPool) usableAtLocked(att *proxyAttempt, i int, now time.Time) bool {
	if att.excluded(i) {
		return false
	}
	h := p.health[p.endpoints[i].addr]
	if h == nil || !h.down {
		return true
	}
	if !now.Before(h.retryAt) {
		// 試し直しは 1 本の要求に任せる。期限を先に延ばしておかないと、戻ったか
		// 分かるまでの間 (接続の待ちは最大 10 秒) の要求がまとめてこのプロキシへ
		// 行き、止まったままなら全部が待たされる。成功すれば markUp が戻す。
		h.retryAt = now.Add(proxyRetryAfter)
		return true
	}
	return false
}

// claimAt pins att to proxy i when it is usable now (see usableAtLocked).
func (p *proxyPool) claimAt(att *proxyAttempt, i int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.usableAtLocked(att, i, p.now()) {
		return false
	}
	att.pin(i)
	return true
}

// markDown records that a TCP connection to addr failed.
func (p *proxyPool) markDown(addr string, err error) {
	p.mu.Lock()
	h := p.health[addr]
	if h == nil {
		h = &proxyHealth{}
		p.health[addr] = h
	}
	wasDown := h.down
	now := p.now()
	h.down = true
	h.downAt = now
	h.retryAt = now.Add(proxyRetryAfter)
	p.mu.Unlock()
	if !wasDown {
		// URL ではなく host:port を出す。URL は認証情報を含みうる。プロキシが 1 つ
		// なら避ける先が無いので、その旨の文面にする (要求は今と同じく失敗する)。
		msg := "safehttp: forward proxy is unreachable; using the other proxies until it answers again"
		if len(p.endpoints) == 1 {
			msg = "safehttp: forward proxy is unreachable; outbound requests fail until it answers again"
		}
		p.logger.Warn(msg, "proxy", addr, "retryAfter", proxyRetryAfter.String(), "error", err)
	}
}

// markUp records that a TCP connection to addr, started at startedAt, was
// established. It does not bring back a proxy that was marked down after the
// connection started.
func (p *proxyPool) markUp(addr string, startedAt time.Time) {
	p.mu.Lock()
	h := p.health[addr]
	wasDown := h != nil && h.down
	if wasDown && startedAt.Before(h.downAt) {
		wasDown = false
	} else if wasDown {
		h.down = false
	}
	p.mu.Unlock()
	if wasDown {
		p.logger.Info("safehttp: forward proxy is reachable again", "proxy", addr)
	}
}

// proxyFor is the Transport.Proxy step after the destination check: it picks
// the proxy for req and records the choice in the request's attempt.
//
// 選んだものを「試した」とは記録しない (#4291 のレビュー)。net/http は 1 回の
// RoundTrip の中でも、使い回した接続が閉じていたときなどに Transport.Proxy を
// 呼び直して送り直す。ここで除くと、プロキシが 1 つなら errNoProxyLeft で落ち、
// 複数なら健全なプロキシの中の送り直しが別のプロキシへ流れる。除くのは
// ProxyFailover が proxyconnect を受けて送り直すときだけ。
//
// ProxyFailover が送り直し用に予約したもの (reserve) があれば、それを使う。
func (p *proxyPool) proxyFor(req *http.Request) (*url.URL, error) {
	att, _ := req.Context().Value(proxyAttemptKey{}).(*proxyAttempt)
	i, ok := att.pinned()
	if !ok {
		i = p.pick(att)
	}
	if i < 0 {
		return nil, errNoProxyLeft
	}
	att.chose(p, i)
	// https の proxy も http として渡す。TLS はこちらで張り、その中で CONNECT を
	// 書き換える (#4509、proxy_connect.go)。
	return p.endpoints[i].goURL(), nil
}

// dial dials a proxy address and updates its health.
func (p *proxyPool) dial(ctx context.Context, d func(ctx context.Context, network, addr string) (net.Conn, error), network, addr string) (net.Conn, error) {
	startedAt := p.now()
	conn, err := d(ctx, network, addr)
	if err != nil {
		// net/http は要求の取り消しを接続の試みに伝えない (取り消されても接続は
		// 続け、次の要求に回す)。ctx が終わっているのは CloseIdleConnections など
		// こちらの都合で止めたときなので、プロキシの故障には数えない。
		if ctx.Err() == nil {
			p.markDown(addr, err)
		}
		return nil, err
	}
	p.markUp(addr, startedAt)
	return conn, nil
}

type proxyAttemptKey struct{}

// proxyAttempt carries, through the request context, which proxies one
// request has given up on, which one Transport.Proxy chose last, and the one
// reserved for the resend. ProxyFailover creates it; Transport.Proxy fills it.
type proxyAttempt struct {
	mu   sync.Mutex
	skip []bool
	pool *proxyPool
	last int
	// next は送り直しのために予約したもの (-1 なら予約なし)。
	next int
	// relayClaim はこの要求が取った中継 Worker の試し直しの番 (延ばした後の
	// 期限)。取っていなければ zero。中継へ送らずに終えたときに返すため (#4304)。
	relayClaim time.Time
}

func newProxyAttempt() *proxyAttempt { return &proxyAttempt{last: -1, next: -1} }

// pinned returns the proxy reserved for the resend, if any.
func (a *proxyAttempt) pinned() (int, bool) {
	if a == nil {
		return -1, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.next, a.next >= 0
}

func (a *proxyAttempt) pin(i int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.next = i
}

// excluded reports whether proxy i is excluded for this request. A nil
// attempt (the transport used without ProxyFailover) excludes nothing.
func (a *proxyAttempt) excluded(i int) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return i < len(a.skip) && a.skip[i]
}

func (a *proxyAttempt) chose(p *proxyPool, i int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pool, a.last = p, i
}

// chosen returns the pool and index of the proxy chosen last, or -1.
func (a *proxyAttempt) chosen() (*proxyPool, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pool, a.last
}

// exclude marks proxy i (of n) as given up on for this request.
func (a *proxyAttempt) exclude(i, n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.skip) < n {
		a.skip = append(a.skip, make([]bool, n-len(a.skip))...)
	}
	a.skip[i] = true
}

// ProxyFailover wraps a transport built by NewSSRFSafeTransport with several
// proxies (WithProxies) so that a request whose connection to the chosen
// proxy failed is sent again through the next proxy.
//
// Only failures that net/http reports as "proxyconnect" (dialing the proxy,
// or the TLS handshake with an https proxy) are retried: the request has not
// left this host yet. Anything later (the proxy's answer to CONNECT, an error
// response, a connection closed mid-response) is returned as is, because the
// request may already have reached the destination. A request with a body is
// retried only when GetBody can rewind it. The request is sent again only
// while another proxy is usable (not down, or due to be tried again; those
// are tried in order): when every other proxy is down and not yet due, the
// error is returned without sending again. The
// request never falls back to a direct connection.
//
// With zero or one proxy, or around a transport without proxies, the wrapper
// behaves exactly like rt.
func ProxyFailover(rt http.RoundTripper) http.RoundTripper {
	return &proxyFailover{next: rt}
}

type proxyFailover struct {
	next http.RoundTripper
}

// Unwrap returns the wrapped RoundTripper.
func (f *proxyFailover) Unwrap() http.RoundTripper { return f.next }

func (f *proxyFailover) RoundTrip(req *http.Request) (*http.Response, error) {
	att := newProxyAttempt()
	ctx := context.WithValue(req.Context(), proxyAttemptKey{}, att)
	r := req.WithContext(ctx)
	for {
		resp, err := f.next.RoundTrip(r)
		if err == nil || !isProxyConnectError(err) || req.Context().Err() != nil {
			return resp, err
		}
		pool, i := att.chosen()
		if pool == nil || i < 0 {
			return resp, err
		}
		att.exclude(i, len(pool.endpoints))
		// body の巻き戻しを先に確かめる。予約 (reserve) は試し直しの番 (期限の
		// 延長) を使うので、送り直さない要求に使わせない。
		var body io.ReadCloser
		if req.Body != nil && req.Body != http.NoBody {
			// 前の試みの body は Transport が閉じている。巻き戻せない body は
			// 送り直さない (次の要求は止まったプロキシを避けるので、それで足りる)。
			if req.GetBody == nil {
				return resp, err
			}
			b, gerr := req.GetBody()
			if gerr != nil {
				return resp, err
			}
			body = b
		}
		// 全部止まっていて期限前なら送り直さない。送り直すと 1 本の要求が全部の
		// プロキシへ順に接続しに行き、それぞれで接続の待ち (最大 10 秒) を踏む。
		if !pool.reserve(att) {
			if body != nil {
				_ = body.Close()
			}
			return resp, err
		}
		if body != nil {
			r = req.WithContext(ctx)
			r.Body = body
		}
	}
}

// isProxyConnectError reports whether err is net/http's error for a failure
// to reach the proxy itself (dial or TLS with the proxy), before anything of
// the request was sent.
func isProxyConnectError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "proxyconnect"
}
