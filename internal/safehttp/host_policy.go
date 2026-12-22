package safehttp

import (
	"log/slog"
	"net"
	"sort"
	"strings"
)

// 連合先のサーバーごとの、外向きの接続の経路と address family (#4510、親 #3482)。
//
// safehttp は DB を知らない。設定はメモリだけを読む HostPolicies として受け取り、
// 名前の解決 (直接つなぐとき、proxy への CONNECT、#4509) と、経路の選び方
// (Transport.Proxy、RouteFailover) で使う。

// HostRoute is the outbound route of a host. The zero value follows the
// server-wide settings.
type HostRoute string

const (
	// HostRouteDefault follows the server-wide settings.
	HostRouteDefault HostRoute = ""
	// HostRouteDirect connects directly: no forward proxy and no relay. The
	// destination is checked as every direct connection is.
	HostRouteDirect HostRoute = "direct"
	// HostRouteProxy goes through the forward proxies only, never the relay.
	HostRouteProxy HostRoute = "proxy"
	// HostRouteRelay tries the relay Worker first whatever the purpose,
	// when the relay accepts the request.
	HostRouteRelay HostRoute = "relay"
)

// HostFamily is the address family of the connections to a host. The zero
// value follows the server-wide outgoingAddressFamily.
type HostFamily string

const (
	// HostFamilyDefault follows outgoingAddressFamily.
	HostFamilyDefault HostFamily = ""
	// HostFamilyIPv4 connects over IPv4 only.
	HostFamilyIPv4 HostFamily = "ipv4"
	// HostFamilyIPv6 connects over IPv6 only.
	HostFamilyIPv6 HostFamily = "ipv6"
	// HostFamilyPreferIPv4 tries the IPv4 addresses first, then the others.
	HostFamilyPreferIPv4 HostFamily = "prefer-ipv4"
	// HostFamilyPreferIPv6 tries the IPv6 addresses first, then the others.
	HostFamilyPreferIPv6 HostFamily = "prefer-ipv6"
)

// HostPolicy is the outbound policy of one host.
type HostPolicy struct {
	Route  HostRoute
	Family HostFamily
}

// IsDefault reports whether p follows the server-wide settings in every way.
func (p HostPolicy) IsDefault() bool {
	return p.Route == HostRouteDefault && p.Family == HostFamilyDefault
}

// HostPolicies gives the outbound policy of a host. host is lowercase, in
// punycode and without a port. It is called on every request and every
// connection, so it must answer from memory without blocking.
type HostPolicies interface {
	HostPolicy(host string) HostPolicy
}

// WithHostPolicies applies the per-host policies of p (#4510). Both
// NewSSRFSafeTransport and NewRoutes read it: the transport for the address
// family and the direct route, the routes for the relay. A nil p is a no-op.
func WithHostPolicies(p HostPolicies) Option {
	return func(o *transportOptions) { o.hostPolicies = p }
}

// hostPolicy returns the policy of host under p, the default one when p is nil.
func hostPolicy(p HostPolicies, host string) HostPolicy {
	if p == nil {
		return HostPolicy{}
	}
	return p.HostPolicy(host)
}

// orderByFamily returns ips with the addresses of the preferred family first,
// keeping the resolver's order otherwise. prefer is "ipv4" or "ipv6".
//
// 優先する family が 1 つも無くても失敗にしない (prefer は順番だけを変える)。
func orderByFamily(ips []net.IPAddr, prefer string) []net.IPAddr {
	out := append([]net.IPAddr(nil), ips...)
	sort.SliceStable(out, func(i, j int) bool {
		return matchFamily(out[i].IP, prefer) && !matchFamily(out[j].IP, prefer)
	})
	return out
}

// policyHost returns the name host is looked up under in HostPolicies: the
// form proxyDestHost gives (lowercase, punycode). A name it cannot convert is
// returned lowercased (it then matches nothing).
func policyHost(host string) string {
	if h, err := proxyDestHost(host); err == nil {
		return h
	}
	return strings.ToLower(host)
}

// logHostRoute records at debug level that the route of a request to host was
// chosen by the host's setting (#4510).
//
// 経路の数 (#4358) は経路の名前で数えるので、ホストの設定で選んだかは数に
// 出ない (名前を分けると、同じ経路の数が分かれる)。どのホストが設定で経路を
// 変えたかは、このログで追う。要求ごとに出るので debug にする。
func logHostRoute(logger *slog.Logger, host string, route HostRoute) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("safehttp: route chosen by the host's setting", slog.String("host", host), slog.String("route", string(route)))
}
