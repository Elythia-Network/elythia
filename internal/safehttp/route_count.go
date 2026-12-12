package safehttp

import (
	"context"
	"net"
	"net/http/httptrace"
	"sync"
	"time"
)

// Route names used by the route counts (#4358). A forward proxy is named by
// RouteNameProxy, the relay Worker by RelayRouteName.
const (
	// RouteNameDirect is a request sent without a proxy: to a host in
	// proxyBypassHosts, or when no proxy is configured.
	RouteNameDirect = "direct"
	// RouteNameNone is a request refused before any route was chosen, for
	// example by the destination check.
	RouteNameNone = "none"
)

// RouteNameProxy returns the route name of the forward proxy dialled at addr
// (host:port). The name carries no credentials of the proxy URL.
func RouteNameProxy(addr string) string { return "proxy:" + addr }

// Route results of the route counts (#4358).
const (
	// RouteResultResponse is the last route of a request, which got a response.
	RouteResultResponse = "response"
	// RouteResultError is the last route of a request, which returned an error.
	RouteResultError = "error"
	// RouteResultRetried is a route that did not deliver the request, which was
	// then sent again through the next route.
	RouteResultRetried = "retried"
)

// RouteCountKey is one cell of the route counts.
type RouteCountKey struct {
	Route   string
	Purpose Purpose
	Result  string
}

// routeTrace records the routes one request went through, in order.
//
// 数える層 (countingTransport) が context に入れ、経路を選ぶ層 (Transport.Proxy
// と中継の送り直し) と、接続を受け取ったとき (httptrace の GotConn) に書く。
// Transport は使い回した接続が閉じていたときなどに Proxy を呼び直し、Proxy で
// 選んだ経路の接続は GotConn でもう一度届くので、同じ経路が続いたら 1 回と数える。
//
// GotConn でも書くのは、HTTP/2 で接続を使い回すとき、Transport が Proxy を呼ばず
// に既存の接続へ送るから (#4360)。Proxy でも書き続けるのは、接続できなかった
// 試み (GotConn が来ない) も数えるため。
type routeTrace struct {
	mu     sync.Mutex
	routes []string
	// tentative は、末尾の経路が Proxy で選んだだけで、まだその経路の接続を
	// 受け取っていないことを表す。HTTP/2 では、同じ宛先へ同時に張った接続の
	// うち先に登録された 1 本へ要求がまとめられ、Proxy で選んだのと別の経路の
	// 接続で送られることがある。そのときは選んだ経路を送り直しと数えず、
	// 使った接続の経路に置き換える。本当の送り直しでは、その前に Proxy が
	// もう一度呼ばれ、次の経路が末尾に来る。
	tentative bool
	// paused が 0 より大きい間は、GotConn で届いた接続を数えない。中継 Worker
	// へ送る間に使う (Worker への接続は宛先への経路ではない)。
	paused int
}

type routeTraceKey struct{}

// withRouteTrace returns ctx carrying a new routeTrace, and a client trace
// that records the route of each connection the request gets.
func withRouteTrace(ctx context.Context) (context.Context, *routeTrace) {
	t := &routeTrace{}
	ctx = context.WithValue(ctx, routeTraceKey{}, t)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: t.gotConn}), t
}

// traceRoute records that the request of ctx goes through route. It does
// nothing when the request is not counted.
func traceRoute(ctx context.Context, route string) {
	traceRouteAs(ctx, route, false)
}

// traceChosenRoute records route as chosen by Transport.Proxy: the connection
// the request then gets may replace it (see routeTrace.tentative).
func traceChosenRoute(ctx context.Context, route string) {
	traceRouteAs(ctx, route, true)
}

func traceRouteAs(ctx context.Context, route string, tentative bool) {
	t, ok := ctx.Value(routeTraceKey{}).(*routeTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.routes); n > 0 && t.routes[n-1] == route {
		t.tentative = t.tentative && tentative
		return
	}
	t.routes = append(t.routes, route)
	t.tentative = tentative
}

// gotConn records the route of the connection a request got, new or reused.
// Connections not made by NewSSRFSafeTransport carry no route and are ignored.
func (t *routeTrace) gotConn(info httptrace.GotConnInfo) {
	route := connRoute(info.Conn)
	if route == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.paused > 0 {
		return
	}
	n := len(t.routes)
	switch {
	case n > 0 && t.routes[n-1] == route:
	case n > 1 && t.tentative && t.routes[n-2] == route:
		// 置き換えると同じ経路が続くので、1 回にまとめる。
		t.routes = t.routes[:n-1]
	case n > 0 && t.tentative:
		t.routes[n-1] = route
	default:
		t.routes = append(t.routes, route)
	}
	t.tentative = false
}

// pauseRouteTrace stops recording the connections of the request of ctx until
// the returned function is called. It does nothing when the request is not
// counted.
func pauseRouteTrace(ctx context.Context) (resume func()) {
	t, ok := ctx.Value(routeTraceKey{}).(*routeTrace)
	if !ok {
		return func() {}
	}
	t.mu.Lock()
	t.paused++
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		t.paused--
		t.mu.Unlock()
	}
}

// routedConn is a connection made by NewSSRFSafeTransport, with the route it
// goes through (RouteNameDirect or RouteNameProxy).
//
// net.Conn を埋め込むだけなので、*net.TCPConn の ReadFrom (splice / sendfile)
// は平文の http:// の宛先へ body を送るときに効かなくなる。外向きはほぼ TLS で、
// TLS の上ではもともと効かないので受け入れた。
type routedConn struct {
	net.Conn
	route string
}

// connRoute returns the route of c, looking under TLS layers (a request to an
// https:// destination through a proxy runs TLS over the tunnel to the proxy).
// It returns "" when c was not made by NewSSRFSafeTransport.
func connRoute(c net.Conn) string {
	for c != nil {
		switch v := c.(type) {
		case *routedConn:
			return v.route
		case interface{ NetConn() net.Conn }:
			c = v.NetConn()
		default:
			return ""
		}
	}
	return ""
}

func (t *routeTrace) list() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.routes...)
}

// routeCounts is the per-route part of a RequestCounter.
type routeCounts struct {
	mu sync.Mutex
	m  map[RouteCountKey]uint64
}

func (c *routeCounts) add(routes []string, p Purpose, failed bool) {
	if len(routes) == 0 {
		routes = []string{RouteNameNone}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = make(map[RouteCountKey]uint64)
	}
	last := len(routes) - 1
	for _, r := range routes[:last] {
		c.m[RouteCountKey{Route: r, Purpose: p, Result: RouteResultRetried}]++
	}
	result := RouteResultResponse
	if failed {
		result = RouteResultError
	}
	c.m[RouteCountKey{Route: routes[last], Purpose: p, Result: result}]++
}

// DrainRoutes returns the route counts since the last call and resets them
// (#4358). The caller adds them to a store shared by every process.
func (c *RequestCounter) DrainRoutes() map[RouteCountKey]uint64 {
	c.routes.mu.Lock()
	defer c.routes.mu.Unlock()
	m := c.routes.m
	c.routes.m = nil
	return m
}

// RestoreRoutes adds counts back, for a caller that could not store what
// DrainRoutes returned and wants to try again later.
func (c *RequestCounter) RestoreRoutes(m map[RouteCountKey]uint64) {
	if len(m) == 0 {
		return
	}
	c.routes.mu.Lock()
	defer c.routes.mu.Unlock()
	if c.routes.m == nil {
		c.routes.m = make(map[RouteCountKey]uint64, len(m))
	}
	for k, v := range m {
		c.routes.m[k] += v
	}
}

// RouteStatus is the state of one outbound route as this process sees it
// (#4358).
type RouteStatus struct {
	// Name is the route name used by the route counts (RouteNameProxy or
	// RelayRouteName).
	Name string
	// Down reports that the route failed and is avoided until RetryAt.
	Down bool
	// DownSince is when the route was last marked down (zero when up).
	DownSince time.Time
	// RetryAt is when the route is tried again (zero when up).
	RetryAt time.Time
	// QuotaReached reports that the relay Worker reached its daily limit and is
	// not used until 00:00 UTC.
	QuotaReached bool
	// Disabled reports that an administrator turned the relay Worker off.
	Disabled bool
}

// Status returns the state of the routes in the order of the routes (the
// order they are tried, except that the purposes the relay prefers try it
// first). relay is the relay Worker of the routes, or nil when it could not
// be built.
func (r *Routes) Status(relay *WorkersRelay) []RouteStatus {
	proxies := r.pool.status()
	out := make([]RouteStatus, 0, len(proxies)+1)
	for i := 0; i <= len(proxies); i++ {
		if i == r.relayAt && relay != nil {
			out = append(out, relay.status())
		}
		if i < len(proxies) {
			out = append(out, proxies[i])
		}
	}
	return out
}

func (p *proxyPool) status() []RouteStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]RouteStatus, len(p.endpoints))
	for i, ep := range p.endpoints {
		s := RouteStatus{Name: RouteNameProxy(ep.addr)}
		if h := p.health[ep.addr]; h != nil && h.down {
			s.Down, s.DownSince, s.RetryAt = true, h.downAt, h.retryAt
		}
		out[i] = s
	}
	return out
}

func (r *WorkersRelay) status() RouteStatus {
	s := RouteStatus{Name: RelayRouteName, Disabled: r.disabled()}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down {
		s.Down, s.DownSince, s.RetryAt = true, r.downAt, r.retryAt
	}
	s.QuotaReached = r.quotaDay == relayDay(r.now())
	return s
}
