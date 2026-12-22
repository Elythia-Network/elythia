package safehttp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
)

// Routes is the ordered list of outbound routes (#4304): the forward proxies
// and, at most once, the position of the relay Worker, in the order of
// `proxies`. The relay itself is given to RouteFailover.
//
// 中継 Worker を持たせない。Worker への Transport を組むのに外向きの共通の
// 設定 (Routes を含む) を使うので、持たせると組み立てが循環する。
type Routes struct {
	pool *proxyPool
	// relayAt は一覧で中継 Worker より前にあるプロキシの数。無ければ -1。
	relayAt int
	// hostPolicies は連合先ごとの経路 (#4510)。nil なら全部既定。
	hostPolicies HostPolicies
	logger       *slog.Logger
}

// NewRoutes builds the routes of entries: proxy URLs, and RelayRouteName at
// the position of the relay. opts are read for WithHostPolicies (the
// per-server route, #4510) and for the test hooks of the proxy pool; the
// transport given to WithRoutes must have the same WithHostPolicies.
//
// 少なくとも 1 つのプロキシが要る (internal/config が検査する)。プロキシの無い
// 一覧では、中継を使えない要求が直接つながってしまうため。
func NewRoutes(entries []string, opts ...Option) (*Routes, error) {
	o := transportOptions{}
	for _, fn := range opts {
		fn(&o)
	}
	logger := o.logger
	if logger == nil {
		logger = slog.Default()
	}
	var proxies []string
	seen := proxyAddrSet{}
	r := &Routes{relayAt: -1}
	for _, e := range entries {
		if e != RelayRouteName && seen.skip(e, logger) {
			continue
		}
		if e == RelayRouteName {
			if r.relayAt >= 0 {
				return nil, errors.New("safehttp: the relay worker is listed twice")
			}
			r.relayAt = len(proxies)
			continue
		}
		proxies = append(proxies, e)
	}
	r.pool = newProxyPool(proxies, o.now, logger)
	r.hostPolicies = o.hostPolicies
	r.logger = logger
	if r.pool == nil {
		return nil, errors.New("safehttp: routes need at least one forward proxy")
	}
	return r, nil
}

// HasRelay reports whether the routes include the relay Worker.
func (r *Routes) HasRelay() bool { return r.relayAt >= 0 }

// route is one choice of RouteFailover.
type route int

const (
	routeNone route = iota
	routeProxy
	routeRelay
)

// choose returns the first route in order that att has not given up on and
// that is usable now, claiming its retry when it is due. A chosen proxy is
// pinned to att. relayAt is the position of the relay for this request
// (r.relayAt, or 0 when its purpose prefers the relay). relayOK is false when
// the relay is not to be used for this request.
func (r *Routes) choose(att *proxyAttempt, relay *WorkersRelay, relayAt int, relayOK bool) route {
	n := len(r.pool.endpoints)
	for i := 0; i <= n; i++ {
		if i == relayAt && relayOK && relay.usable(att) {
			return routeRelay
		}
		if i < n && r.pool.claimAt(att, i) {
			return routeProxy
		}
	}
	return routeNone
}

// RouteFailover wraps a transport built with WithRoutes(r) so that each
// request goes through the first usable route of r (relay at the position of
// the relay Worker), and a request that
// failed before reaching its destination is sent again through the next one.
//
// A request goes through the relay only when the relay accepts it (purpose,
// https, method, host; see WorkersRelay) and no proxy before the relay is
// usable. For the purposes the relay prefers (WorkersRelayConfig.PreferFor),
// the relay comes before every proxy. A request is sent again only after a
// failure that did not reach the destination: a failed connection to a proxy
// (as ProxyFailover), or a failure of the relay that the relay reports as not
// delivered. When no route
// is usable, the first attempt goes through the transport, which picks a down
// proxy as without the relay; it never connects directly.
//
// Without the relay in r, or with a nil relay, the wrapper behaves as
// ProxyFailover.
func RouteFailover(rt http.RoundTripper, r *Routes, relay *WorkersRelay) http.RoundTripper {
	if r == nil || !r.HasRelay() || relay == nil {
		return ProxyFailover(rt)
	}
	return &routeFailover{next: rt, routes: r, relay: relay}
}

type routeFailover struct {
	next   http.RoundTripper
	routes *Routes
	relay  *WorkersRelay
}

// Unwrap returns the wrapped RoundTripper.
func (f *routeFailover) Unwrap() http.RoundTripper { return f.next }

func (f *routeFailover) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.relay.bypassed(req) {
		// proxyBypassHosts の宛先は直接つなぐ (Transport.Proxy が nil を返す)。
		// 経路を選ぶと、止まったプロキシの試し直しの番を使わずに捨ててしまう。
		return f.next.RoundTrip(req)
	}
	// 連合先ごとの経路 (#4510)。direct は bypass と同じく直接つなぐ (Transport.Proxy
	// も同じ設定を読んで nil を返す)。
	var policy HostPolicy
	host, hostErr := proxyDestHost(req.URL.Hostname())
	if hostErr == nil {
		policy = hostPolicy(f.routes.hostPolicies, host)
	}
	if policy.Route == HostRouteDirect {
		return f.next.RoundTrip(req)
	}
	// 宛先の検査を、経路を選ぶ前に行う。選ぶと止まった経路の試し直しの番を
	// 取るので、どの経路でも断る宛先に番を使わせない。プロキシの経路
	// (Transport.Proxy) と中継の経路も、それぞれ同じ検査をする。
	//
	// そのため新しい宛先では名前解決が 1 回増える (どれも 30 秒覚える)。検査の
	// キャッシュを Transport と分けているのは、Transport ごとに allowedPrivate
	// Networks が違いうるから。失敗は覚えないので、解決できない宛先への要求は
	// 今までどおり 1 回で断る。増えるのは解決できる新しい宛先の 1 回だけなので
	// 受け入れた (#4304 のレビュー)。
	if err := f.relay.checkDestination(req); err != nil {
		closeRequestBody(req)
		return nil, err
	}
	att := newProxyAttempt()
	ctx := context.WithValue(req.Context(), proxyAttemptKey{}, att)
	relayOK := f.relay.eligible(req)
	relayAt := f.routes.relayAt
	if f.relay.preferred(req) {
		// 用途ごとに中継を先頭へ繰り上げる (#4413)。繰り上げるのは中継の位置
		// だけで、プロキシ同士の並びは変えない。中継が使えなければ、残りは
		// proxies の並びのとおりに試す。
		relayAt = 0
	}
	switch policy.Route {
	case HostRouteProxy:
		// 中継を使わない。プロキシの並びは変えない。
		if relayOK {
			logHostRoute(f.routes.logger, host, HostRouteProxy)
		}
		relayOK = false
	case HostRouteRelay:
		// 用途を問わず、中継を先頭へ繰り上げる。中継が受け付けない要求
		// (eligible が false) は、今どおりプロキシで送る。
		if relayOK && relayAt != 0 {
			logHostRoute(f.routes.logger, host, HostRouteRelay)
		}
		relayAt = 0
	}
	r := req.WithContext(ctx)
	var lastResp *http.Response
	var lastErr error
	for first := true; ; first = false {
		switch f.routes.choose(att, f.relay, relayAt, relayOK) {
		case routeRelay:
			relayOK = false
			traceRoute(r.Context(), RelayRouteName)
			resp, err := f.relay.roundTrip(r)
			var nd *errRelayNotDelivered
			if err == nil || !errors.As(err, &nd) {
				return resp, err
			}
			lastResp, lastErr = resp, err
		case routeProxy:
			resp, err := f.next.RoundTrip(r)
			if err == nil || !isProxyConnectError(err) {
				return resp, err
			}
			if pool, i := att.chosen(); pool != nil && i >= 0 {
				att.exclude(i, len(pool.endpoints))
			}
			lastResp, lastErr = resp, err
		default:
			if first {
				// どの経路も使えない: プロキシの選び方 (一番早く試し直す予定の
				// もの) に任せる。直接はつながない。
				return f.next.RoundTrip(r)
			}
			// 送り直す先が無い: 最後の失敗を返す。
			closeRequestBody(r)
			return lastResp, lastErr
		}
		if req.Context().Err() != nil {
			return lastResp, lastErr
		}
		body, ok := rewind(req)
		if !ok {
			return lastResp, lastErr
		}
		r = req.WithContext(ctx)
		r.Body = body
	}
}

func closeRequestBody(r *http.Request) {
	if r.Body != nil && r.Body != http.NoBody {
		_ = r.Body.Close()
	}
}
