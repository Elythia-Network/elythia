package safehttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The headers of the protocol between the server and the relay Worker
// (tools/workers-relay). The Worker strips every header with the
// RelayHeaderPrefix from the destination's response, so a destination cannot
// forge them.
const (
	RelayHeaderPrefix = "X-Elythia-Relay"
	// RelayHeaderURL carries the destination URL of the relayed request.
	RelayHeaderURL = "X-Elythia-Relay-URL"
	// RelayHeaderAuth carries the shared secret.
	RelayHeaderAuth = "X-Elythia-Relay-Auth"
	// RelayHeaderAccept carries the Accept header of the relayed request: the
	// request to the Worker itself asks for application/problem+json, so
	// that an error of the Cloudflare platform comes back as JSON.
	RelayHeaderAccept = "X-Elythia-Relay-Accept"
	// RelayHeaderOK marks a response that is the destination's.
	RelayHeaderOK = "X-Elythia-Relay"
	// RelayHeaderError marks an error of the Worker and names its kind.
	RelayHeaderError = "X-Elythia-Relay-Error"
)

// The kinds of RelayHeaderError.
const (
	// relayErrAuth: the secret was refused. The destination was not contacted.
	relayErrAuth = "auth"
	// relayErrInput: the request was refused before contacting the
	// destination (bad URL, too large a body, ...).
	relayErrInput = "input"
	// relayErrProtocol: the request did not match the Worker's protocol (path,
	// method): the endpoint or the Worker is misconfigured.
	relayErrProtocol = "protocol"
	// relayErrUnreachable: the Worker could not reach the destination (DNS,
	// connection, TLS), so the request did not reach it.
	relayErrUnreachable = "unreachable"
)

// relayQuotaErrorCode is the Cloudflare error code of a Worker over its daily
// request limit (Error 1027).
const relayQuotaErrorCode = 1027

// RelayRouteName is the entry of `proxies` that places the relay Worker in the
// list of routes.
const RelayRouteName = "workers"

// RelayDailyCounter counts the requests sent to the relay Worker per UTC day,
// across the processes of the server. Incr adds one to day (YYYY-MM-DD) and
// returns the new count.
type RelayDailyCounter interface {
	Incr(ctx context.Context, day string) (int64, error)
}

// WorkersRelayConfig configures NewWorkersRelay.
type WorkersRelayConfig struct {
	// Endpoint is the base URL of the relay Worker.
	Endpoint string
	// Secrets are the shared secrets, tried in order (one or two, so that a
	// secret can be replaced without stopping).
	Secrets []string
	// Purposes are the purposes whose requests may use the relay.
	Purposes []Purpose
	// PreferFor are the purposes whose requests try the relay before every
	// forward proxy (#4413). The others try it at its position in the
	// routes. A purpose not in Purposes never uses the relay.
	PreferFor []Purpose
	// DailyLimit is the number of requests per UTC day after which the relay
	// is not used until the next UTC day. 0 means no limit.
	DailyLimit int64
	// Counter counts the requests per day. nil disables DailyLimit.
	Counter RelayDailyCounter
	// Transport sends the requests to the Worker.
	Transport http.RoundTripper
	// AllowedPrivateNetworks and BypassHosts are the server's
	// allowedPrivateNetworks and proxyBypassHosts.
	AllowedPrivateNetworks []string
	BypassHosts            []string
	// Lookup resolves the destinations for the SSRF check. nil uses the
	// default resolver.
	Lookup func(ctx context.Context, host string) ([]net.IPAddr, error)
	// Now and Logger are for tests. nil uses time.Now and slog.Default().
	Now    func() time.Time
	Logger *slog.Logger
	// Disabled reports whether an administrator turned the relay off (#4358).
	// While it returns true the relay is skipped and the next route is used.
	// nil means never disabled. It is called for every request, so it must be
	// cheap (a cached value).
	Disabled func() bool
}

// WorkersRelay is the route through the relay Worker (#4304): the request is
// rewritten to the Worker's endpoint, and the Worker sends it to the
// destination.
//
// 中継 Worker は宛先へ自分でつなぐので、接続先の IP を見る DialContext の検査が
// 効かない。送る前に宛先を名前解決して検査する (プロキシの経路と同じ
// checkProxiedHost)。名前の解決は Cloudflare の側で行われ直すので、検査の後に
// 応答を内部の IP へ切り替えられる窓はプロキシと同じく残るが、Cloudflare の
// edge から運営者の内部のネットワークへは届かない。
type WorkersRelay struct {
	endpoint    *url.URL
	secrets     []string
	purposes    map[Purpose]bool
	preferFor   map[Purpose]bool
	dailyLimit  int64
	counter     RelayDailyCounter
	next        http.RoundTripper
	allowedNets []*net.IPNet
	bypass      map[string]struct{}
	lookup      lookupFunc
	cache       *proxyCheckCache
	// destCache は経路を選ぶ前の宛先の検査 (checkDestination) の結果。cache は
	// 中継へ出してよいか (allowedPrivateNetworks を除いた検査) の結果。
	destCache *proxyCheckCache
	now       func() time.Time
	logger    *slog.Logger

	// secret は今使っているシークレットの添字。
	secret atomic.Int32

	// isDisabled は管理者が中継を止めたか (#4358)。nil なら止めない。
	isDisabled func() bool

	mu sync.Mutex
	// down は止まったとみなしていること。retryAt を過ぎたら 1 本の要求で試し直す。
	down    bool
	downAt  time.Time
	retryAt time.Time
	// quotaDay は当日の件数を使い切った UTC の日付。その日の間は使わない。
	quotaDay string
	// sent は sentDay (UTC の日付) に数えた、このサーバー群が送った件数。
	sent    int64
	sentDay string
	// counterWarnedAt は件数を数え損ねたときの warn を出した時刻 (1 分に 1 行)。
	counterWarnedAt time.Time
}

// NewWorkersRelay returns the relay route of cfg.
func NewWorkersRelay(cfg WorkersRelayConfig) (*WorkersRelay, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("safehttp: invalid relay endpoint")
	}
	if len(cfg.Secrets) == 0 {
		return nil, errors.New("safehttp: the relay needs a secret")
	}
	if cfg.Transport == nil {
		return nil, errors.New("safehttp: the relay needs a transport")
	}
	r := &WorkersRelay{
		endpoint:   u,
		secrets:    cfg.Secrets,
		purposes:   make(map[Purpose]bool, len(cfg.Purposes)),
		preferFor:  make(map[Purpose]bool, len(cfg.PreferFor)),
		dailyLimit: cfg.DailyLimit,
		counter:    cfg.Counter,
		next:       cfg.Transport,
		bypass:     make(map[string]struct{}, len(cfg.BypassHosts)),
		lookup:     cfg.Lookup,
		now:        cfg.Now,
		logger:     cfg.Logger,
		isDisabled: cfg.Disabled,
	}
	for _, p := range cfg.Purposes {
		r.purposes[p] = true
	}
	for _, p := range cfg.PreferFor {
		r.preferFor[p] = true
	}
	for _, cidr := range cfg.AllowedPrivateNetworks {
		if _, n, err := net.ParseCIDR(cidr); err == nil {
			r.allowedNets = append(r.allowedNets, n)
		}
	}
	for _, h := range cfg.BypassHosts {
		if n, err := proxyDestHost(h); err == nil {
			h = n
		}
		if h != "" {
			r.bypass[h] = struct{}{}
		}
	}
	if r.lookup == nil {
		r.lookup = net.DefaultResolver.LookupIPAddr
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.logger == nil {
		r.logger = slog.Default()
	}
	r.cache = newProxyCheckCache(r.now)
	r.destCache = newProxyCheckCache(r.now)
	return r, nil
}

// eligible reports whether req may be sent through the relay at all: its
// purpose is one of the relay's, it goes to an https URL by name without
// credentials with GET or POST (with a known length), it is not sent under
// another Host, the Worker sends its URL unchanged when it is signed
// (relaySendsURLAsIs), and its host is not in proxyBypassHosts.
//
// IP リテラルと localhost は、名前解決の前に外す (Workers は IP リテラルの宛先へ
// つながない)。外した要求は次の経路へ回り、そこでの検査を受ける。Worker が
// 断る形 (URL の認証情報、長さの分からない body) もここで外す。
func (r *WorkersRelay) eligible(req *http.Request) bool {
	if !r.purposes[PurposeOf(req.Context())] {
		return false
	}
	if req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Opaque != "" {
		return false
	}
	// Host を差し替えた要求は、中継では URL の host で送られる。
	if req.Host != "" && req.Host != req.URL.Host {
		return false
	}
	// 署名はこの Transport へ渡す前に付いている。リダイレクトを追う要求にも、
	// net/http が Signature を写す。署名の無い要求 (nodeinfo や WebFinger など) は、
	// URL の書き方が直っても同じものを指すので、中継へ渡す。
	if req.Header.Get("Signature") != "" && !relaySendsURLAsIs(req.URL) {
		return false
	}
	switch req.Method {
	case http.MethodGet:
	case http.MethodPost:
		// ContentLength が 0 で body のある要求も、net/http は長さ不明 (chunked)
		// として送る。
		if req.ContentLength < 0 || (req.ContentLength == 0 && req.Body != nil && req.Body != http.NoBody) {
			return false
		}
	default:
		return false
	}
	host, err := proxyDestHost(req.URL.Hostname())
	if err != nil || relayRefusedHost(host) {
		return false
	}
	_, bypass := r.bypass[host]
	return !bypass
}

// relaySendsURLAsIs reports whether the Worker sends the host and the request
// target of u as they are.
//
// Worker は宛先を `new URL()` で読むので、WHATWG の URL の形に直ったものが宛先へ
// 届く。直ると、署名 (HTTP Signatures) の host と (request-target) が実際の要求と
// 合わず、相手が 401 で断る。直る書き方の URL は中継へ渡さず、書いたとおりに送る
// 次の経路へ回す。確かでない書き方も渡さない側に倒す。
func relaySendsURLAsIs(u *url.URL) bool {
	return !u.ForceQuery && relayKeepsHost(u.Host) && relayKeepsPath(u.EscapedPath()) && relayKeepsQuery(u.RawQuery)
}

// relayKeepsHost reports whether hostport is a lower-case ASCII name, with no
// port or a port that is not https's default.
func relayKeepsHost(hostport string) bool {
	host, port, hasPort := strings.Cut(hostport, ":")
	if hasPort {
		// 既定のポートと先頭の 0 は落とされる。
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 443 || strconv.FormatUint(n, 10) != port {
			return false
		}
	}
	for i := range len(host) {
		c := host[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' && c != '_' {
			return false
		}
	}
	return host != ""
}

// relayKeepsPath reports whether path, in its escaped form, has no character
// that is escaped again and no dot segment.
func relayKeepsPath(path string) bool {
	if path == "" {
		// 要求の側も "/" で送る。
		return true
	}
	if path[0] != '/' || !relayKeepsChars(path, "\"#<>?\\^`{}") {
		return false
	}
	for seg := range strings.SplitSeq(path, "/") {
		// %2e も "." と同じに扱われる。
		switch strings.ReplaceAll(strings.ToLower(seg), "%2e", ".") {
		case ".", "..":
			return false
		}
	}
	return true
}

func relayKeepsQuery(query string) bool { return relayKeepsChars(query, "\"#'<>") }

// relayKeepsChars reports whether s is printable ASCII without spaces and
// without the characters of escaped.
func relayKeepsChars(s, escaped string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] >= 0x7f || strings.IndexByte(escaped, s[i]) >= 0 {
			return false
		}
	}
	return true
}

// preferred reports whether the requests of req's purpose try the relay
// before every forward proxy (#4413).
func (r *WorkersRelay) preferred(req *http.Request) bool {
	return r.preferFor[PurposeOf(req.Context())]
}

// bypassed reports whether req goes to a host of proxyBypassHosts.
func (r *WorkersRelay) bypassed(req *http.Request) bool {
	if len(r.bypass) == 0 {
		return false
	}
	host, err := proxyDestHost(req.URL.Hostname())
	if err != nil {
		return false
	}
	_, ok := r.bypass[host]
	return ok
}

// relayRefusedHost reports whether host is an IP literal, a numeric host or a
// localhost name, which the relay never sends to.
func relayRefusedHost(host string) bool {
	h := strings.TrimSuffix(host, ".")
	if h == "" || net.ParseIP(h) != nil || endsInNumber(h) {
		return true
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// usable reports whether the relay may be used now: not down (or due to be
// tried again, which then claims the retry for att) and not over the day's
// limit.
func (r *WorkersRelay) usable(att *proxyAttempt) bool {
	if r.disabled() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.quotaDay == relayDay(now) {
		return false
	}
	if !r.down {
		return true
	}
	if now.Before(r.retryAt) {
		return false
	}
	r.retryAt = now.Add(proxyRetryAfter)
	if att != nil {
		att.mu.Lock()
		att.relayClaim = r.retryAt
		att.mu.Unlock()
	}
	return true
}

func relayDay(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// disabled reports whether an administrator turned the relay off (#4358).
func (r *WorkersRelay) disabled() bool {
	return r.isDisabled != nil && r.isDisabled()
}

// releaseRetry gives back the retry that usable claimed for the request of
// ctx, when it was not sent to the Worker. A retry claimed or a down marked
// since by another request is kept.
func (r *WorkersRelay) releaseRetry(ctx context.Context) {
	att, _ := ctx.Value(proxyAttemptKey{}).(*proxyAttempt)
	if att == nil {
		return
	}
	att.mu.Lock()
	claim := att.relayClaim
	att.relayClaim = time.Time{}
	att.mu.Unlock()
	if claim.IsZero() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down && r.retryAt.Equal(claim) {
		r.retryAt = r.now()
	}
}

// markDown records that the relay failed before the destination was
// contacted.
func (r *WorkersRelay) markDown(reason string, err error) {
	r.mu.Lock()
	wasDown := r.down
	now := r.now()
	r.down = true
	r.downAt = now
	r.retryAt = now.Add(proxyRetryAfter)
	r.mu.Unlock()
	if !wasDown {
		r.logger.Warn("safehttp: relay worker is unavailable; using the other routes until it answers again",
			"endpoint", r.endpoint.Host, "reason", reason, "retryAfter", proxyRetryAfter.String(), "error", err)
	}
}

// markUp records that the relay answered a request started at startedAt.
func (r *WorkersRelay) markUp(startedAt time.Time) {
	r.mu.Lock()
	wasDown := r.down && !startedAt.Before(r.downAt)
	if wasDown {
		r.down = false
	}
	r.mu.Unlock()
	if wasDown {
		r.logger.Info("safehttp: relay worker is available again", "endpoint", r.endpoint.Host)
	}
}

// markQuotaUsed stops the relay until the next UTC day.
//
// 自分が数えた件数 (sent) も記録に出す。数え損ねていないのに上限よりずっと少なければ、
// 件数は Elythia の外で使われている。
func (r *WorkersRelay) markQuotaUsed(reason string) {
	r.mu.Lock()
	day := relayDay(r.now())
	was := r.quotaDay == day
	sent := int64(0)
	if r.sentDay == day {
		sent = r.sent
	}
	r.quotaDay = day
	r.mu.Unlock()
	if !was {
		r.logger.Warn("safehttp: relay worker reached the daily limit; not using it until 00:00 UTC",
			"endpoint", r.endpoint.Host, "reason", reason, "dailyLimit", r.dailyLimit, "sent", sent)
	}
}

// errRelayNotDelivered is a failure of the relay that did not reach the
// destination: RouteFailover sends the request through the next route.
type errRelayNotDelivered struct {
	reason string
	err    error
}

func (e *errRelayNotDelivered) Error() string {
	if e.err != nil {
		return "safehttp: relay worker did not send the request (" + e.reason + "): " + e.err.Error()
	}
	return "safehttp: relay worker did not send the request (" + e.reason + ")"
}

func (e *errRelayNotDelivered) Unwrap() error { return e.err }

// ErrRelayUnknown is returned when the relay failed and the request may have
// reached the destination. It is not sent again.
var ErrRelayUnknown = errors.New("safehttp: relay worker failed; the request may have reached the destination")

// relayErrorBodyMax bounds how much of an error response of the relay is read.
const relayErrorBodyMax = 64 << 10

// roundTrip sends req through the relay Worker.
func (r *WorkersRelay) roundTrip(req *http.Request) (*http.Response, error) {
	if err := r.precheck(req); err != nil {
		// RoundTripper は失敗しても body を閉じる約束。Worker へ送っていない
		// ので、usable で取った試し直しの番も返す。
		closeRequestBody(req)
		r.releaseRetry(req.Context())
		return nil, err
	}

	body := req.Body
	// 起点の添字から順に試す。並行した要求が添字を切り替えても、同じ要求の中で
	// 同じシークレットを 2 度送らない。
	first := r.secret.Load()
	n := int32(len(r.secrets))
	for attempt := int32(0); ; attempt++ {
		i := (first + attempt) % n
		resp, err := r.send(req, body, r.secrets[i])
		var authErr *errRelayAuth
		if !errors.As(err, &authErr) {
			if attempt > 0 {
				r.secret.CompareAndSwap(first, i)
			}
			return resp, err
		}
		// もう 1 つのシークレットで送り直す。入れ替えの間、Worker と Elythia の
		// どちらを先に書き換えても止まらないようにするため。Worker は宛先へ
		// 送っていないので、送り直してよい。
		if attempt+1 >= n {
			r.markDown("auth", nil)
			return nil, &errRelayNotDelivered{reason: "auth"}
		}
		b, ok := rewind(req)
		if !ok {
			r.markDown("auth", nil)
			return nil, &errRelayNotDelivered{reason: "auth"}
		}
		body = b
	}
}

// checkDestination checks the destination of req as every route does
// (checkProxiedHost with allowedPrivateNetworks), with its own cache.
func (r *WorkersRelay) checkDestination(req *http.Request) error {
	host, err := proxyDestHost(req.URL.Hostname())
	if err != nil {
		return err
	}
	if r.destCache.fresh(host) {
		return nil
	}
	if err := checkProxiedHost(req.Context(), r.lookup, host, r.allowedNets); err != nil {
		return err
	}
	r.destCache.store(host)
	return nil
}

// precheck checks the destination of req and counts it against the day's
// limit, before anything is sent to the Worker.
func (r *WorkersRelay) precheck(req *http.Request) error {
	host, err := proxyDestHost(req.URL.Hostname())
	if err != nil {
		return err
	}
	if relayRefusedHost(host) {
		return fmt.Errorf("safehttp: relay refuses host %q: %w", host, ErrSSRFBlocked)
	}
	if !r.cache.fresh(host) {
		// allowedPrivateNetworks で許した内部の宛先は、中継へ出さない (内部の名前
		// と要求の中身が Cloudflare へ出る)。次の経路へ回す。
		if err := checkProxiedHost(req.Context(), r.lookup, host, nil); err != nil {
			if errors.Is(err, ErrSSRFBlocked) && len(r.allowedNets) > 0 &&
				checkProxiedHost(req.Context(), r.lookup, host, r.allowedNets) == nil {
				return &errRelayNotDelivered{reason: "private destination"}
			}
			return err
		}
		r.cache.store(host)
	}
	if r.overDailyLimit(req.Context()) {
		return &errRelayNotDelivered{reason: "daily limit"}
	}
	return nil
}

// overDailyLimit counts the request and reports whether it is over the day's
// limit. A failure to count lets the request through: the Worker itself
// refuses requests over Cloudflare's limit (Error 1027).
func (r *WorkersRelay) overDailyLimit(ctx context.Context) bool {
	if r.counter == nil || r.dailyLimit <= 0 {
		return false
	}
	day := relayDay(r.now())
	n, err := r.counter.Incr(ctx, day)
	if err != nil {
		r.mu.Lock()
		now := r.now()
		warn := now.Sub(r.counterWarnedAt) >= time.Minute
		if warn {
			r.counterWarnedAt = now
		}
		r.mu.Unlock()
		if warn {
			r.logger.Warn("safehttp: could not count the requests of the relay worker", "error", err)
		}
		return false
	}
	r.mu.Lock()
	if day > r.sentDay || (day == r.sentDay && n > r.sent) {
		r.sent, r.sentDay = n, day
	}
	r.mu.Unlock()
	if n > r.dailyLimit {
		r.markQuotaUsed("dailyLimit")
		return true
	}
	return false
}

// errRelayAuth is the Worker refusing the secret.
type errRelayAuth struct{}

func (*errRelayAuth) Error() string { return "safehttp: relay worker refused the secret" }

// rewind returns a fresh copy of req's body, or http.NoBody for a request
// without one. It reports false when the body cannot be rewound.
func rewind(req *http.Request) (io.ReadCloser, bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return http.NoBody, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	b, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	return b, true
}

// send sends req (with body) to the Worker once, using secret.
func (r *WorkersRelay) send(req *http.Request, body io.ReadCloser, secret string) (*http.Response, error) {
	// Worker へ要求のどこかを書いたか。書く前の失敗なら、Worker は宛先へ送って
	// いない。
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteHeaderField: func(string, []string) { wrote.Store(true) },
	}
	// Worker への接続は、宛先への経路の数 (#4358) に入れない。Worker への
	// Transport も Proxy で経路を書き、数える層の GotConn は Worker への接続でも
	// 呼ばれる (httptrace は外側の trace も呼ぶ) ので、どちらも止めて「中継」
	// 1 回として数える (#4360)。
	defer pauseRouteTrace(req.Context())()
	ctx := httptrace.WithClientTrace(context.WithValue(req.Context(), routeTraceKey{}, nil), trace)
	// RouteFailover が要求に留めたプロキシの選び方を、Worker への接続 (viaProxy)
	// に持ち込まない。留めたプロキシは宛先への経路のもので、止まっていることもある。
	ctx = context.WithValue(ctx, proxyAttemptKey{}, (*proxyAttempt)(nil))

	u := *r.endpoint
	u.Path = strings.TrimSuffix(u.Path, "/") + "/relay"
	u.RawPath = ""
	u.RawQuery = ""
	out, err := http.NewRequestWithContext(ctx, req.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	out.ContentLength = req.ContentLength
	out.GetBody = req.GetBody
	out.Header = req.Header.Clone()
	if out.Header == nil {
		out.Header = make(http.Header)
	}
	for k := range out.Header {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), RelayHeaderPrefix) {
			out.Header.Del(k)
		}
	}
	if accept := out.Header.Values("Accept"); len(accept) > 0 {
		out.Header.Set(RelayHeaderAccept, strings.Join(accept, ", "))
	}
	out.Header.Set("Accept", "application/problem+json")
	out.Header.Set(RelayHeaderURL, req.URL.String())
	out.Header.Set(RelayHeaderAuth, secret)

	startedAt := r.now()
	resp, err := r.next.RoundTrip(out)
	if err != nil {
		if !wrote.Load() && req.Context().Err() == nil {
			r.markDown("connect", err)
			return nil, &errRelayNotDelivered{reason: "connect", err: err}
		}
		return nil, err
	}

	if resp.Header.Get(RelayHeaderOK) == "ok" {
		r.markUp(startedAt)
		stripRelayHeaders(resp.Header)
		resp.Request = req
		return resp, nil
	}

	kind := resp.Header.Get(RelayHeaderError)
	errBody, _ := io.ReadAll(io.LimitReader(resp.Body, relayErrorBodyMax))
	_ = resp.Body.Close()
	switch kind {
	case relayErrAuth:
		return nil, &errRelayAuth{}
	case relayErrProtocol:
		// endpoint のパスか Worker の版が合っていない。どの要求も断られるので
		// 止めて、Warn で知らせる。
		r.markDown("protocol", nil)
		return nil, &errRelayNotDelivered{reason: "protocol"}
	case relayErrInput:
		// 要求ごとの拒否 (宛先の形、body の大きさ)。Worker は動いているので
		// 止めない。止めると、宛先を選べる相手が中継を止め続けられる。
		r.markUp(startedAt)
		return nil, &errRelayNotDelivered{reason: "input"}
	case relayErrUnreachable:
		// 宛先の問題なので、Worker は止めない。
		r.markUp(startedAt)
		return nil, &errRelayNotDelivered{reason: "destination unreachable"}
	case "":
		// Worker の応答ではない: Cloudflare の基盤の応答 (Worker が動かなかった、
		// 例外で止まった)。1027 (1 日の上限) だけは Worker が動いていないと
		// 分かるので、次の経路へ回す。それ以外は宛先へ届いたかもしれない。
		if relayPlatformErrorCode(errBody) == relayQuotaErrorCode {
			r.markQuotaUsed("cloudflare 1027")
			return nil, &errRelayNotDelivered{reason: "cloudflare daily limit"}
		}
		r.markDown(fmt.Sprintf("status %d", resp.StatusCode), nil)
		return nil, fmt.Errorf("%w (status %d)", ErrRelayUnknown, resp.StatusCode)
	default:
		r.markUp(startedAt)
		return nil, fmt.Errorf("%w (%s)", ErrRelayUnknown, kind)
	}
}

// relayPlatformErrorCode returns the error_code of a Cloudflare error in the
// RFC 9457 form, or 0.
func relayPlatformErrorCode(body []byte) int {
	var v struct {
		ErrorCode int `json:"error_code"`
	}
	if json.Unmarshal(body, &v) != nil {
		return 0
	}
	return v.ErrorCode
}

func stripRelayHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), RelayHeaderPrefix) {
			delete(h, k)
		}
	}
}
