// Package safehttp provides shared HTTP helpers used across outbound
// fetchers (ActivityPub, WebFinger, URL preview, media proxy). Centralises
// SSRF protection and response size caps so hardening improvements propagate
// everywhere in one place.
package safehttp

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

// privateRanges lists IPv4/IPv6 CIDR blocks considered private or reserved.
var privateRanges []*net.IPNet

func init() {
	// privateRanges は upstream Misskey TS (HttpRequestService.isPrivateIp) が
	// ipaddr.js の `range() !== 'unicast'` で遮断する「非 unicast」集合に揃える。
	// 単なる RFC1918/loopback だけでなく、embedded/relay で内部 IPv4 へ到達しうる
	// NAT64 / 6to4 / rfc6145 や、multicast / documentation / tunneling 等の特殊用途
	// レンジも遮断する。operator が正当に使うレンジは config.allowedPrivateNetworks
	// で opt-out できる (isPrivateIP は allowedNets を privateRanges より先に評価)。
	cidrs := []string{
		// === IPv4 private / reserved (RFC5735 / RFC6890 系) ===
		"0.0.0.0/8",       // unspecified / this-host
		"10.0.0.0/8",      // private (RFC1918)
		"100.64.0.0/10",   // carrier-grade NAT (RFC6598)
		"127.0.0.0/8",     // loopback
		"169.254.0.0/16",  // link-local
		"172.16.0.0/12",   // private (RFC1918)
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation TEST-NET-1
		"192.31.196.0/24", // AS112-v4 (RFC7535)
		"192.52.193.0/24", // AMT anycast (RFC7450)
		"192.88.99.0/24",  // 6to4 relay anycast, deprecated (RFC7526)
		"192.168.0.0/16",  // private (RFC1918)
		"192.175.48.0/24", // AS112 direct delegation (RFC7534)
		"198.18.0.0/15",   // benchmarking (RFC2544)
		"198.51.100.0/24", // documentation TEST-NET-2
		"203.0.113.0/24",  // documentation TEST-NET-3
		"224.0.0.0/4",     // multicast
		"240.0.0.0/4",     // reserved (255.255.255.255 broadcast を内包)
		// === IPv6 private / reserved (ipaddr.js の non-unicast 集合に対応) ===
		// IPv4 の 0.0.0.0/8 と対称に IPv6 unspecified (::) も遮断する。これが無いと
		// `http://[::]:PORT/` が isPrivateIP をすり抜け、Linux の connect(::) が
		// loopback (::1) にルートされて SSRF 保護を回避できる。
		"::/128",  // unspecified
		"::1/128", // loopback
		// IPv4-compatible (RFC4291 で廃止、`::a.b.c.d`)。To4() は展開しないので
		// CIDR で遮断する。Linux は今は接続を拒むが、カーネルや経路の設定に頼らない
		// (ipaddr.js の特殊なレンジにも無いが、表を閉じておく)。
		"::/96",
		"fc00::/7",  // unique-local (RFC4193)
		"fe80::/10", // link-local
		"fec0::/10", // deprecated site-local (RFC3879)
		"ff00::/8",  // multicast (IPv4 224.0.0.0/4 と対称)
		"100::/64",  // discard-only (RFC6666)
		// embedded/relay で内部 IPv4 へ到達しうる SSRF 直結レンジ。To4() は
		// ::ffff:x.x.x.x (ipv4-mapped) しか展開しないため、下記は CIDR で明示遮断する。
		"0:0:0:0:ffff:0:0:0/96", // IPv4-translatable (RFC6145), embeds v4
		"64:ff9b::/96",          // NAT64 well-known prefix (RFC6052), embeds v4
		"64:ff9b:1::/48",        // NAT64 local-use (RFC8215), embeds v4
		"2002::/16",             // 6to4 (RFC3056), embeds v4
		// 2001::/23 は teredo (2001::/32, v4 を埋め込む) を含み、benchmarking /
		// amt / orchid / drone / as112v6(2001:4:112) も 1 本に集約する。本番 unicast
		// (例 Google 2001:4860) は第2 hextet > 0x01ff なので含まれない。
		"2001::/23",
		"2001:db8::/32",     // documentation (RFC3849)
		"2620:4f:8000::/48", // AS112 (RFC7534)
		"3fff::/20",         // documentation (RFC9637)
		"5f00::/16",         // SRv6 SID (RFC9602)
	}
	for _, cidr := range cidrs {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			panic("invalid CIDR in privateRanges: " + cidr)
		}
		privateRanges = append(privateRanges, ipNet)
	}
}

// ErrSSRFBlocked is returned when a connection to a private/reserved IP is blocked.
var ErrSSRFBlocked = fmt.Errorf("safehttp: connection to private IP blocked")

// transportOptions accumulates state from functional Option values.
type transportOptions struct {
	proxyURLs     []string
	bypassHosts   []string
	localAddr     string
	addressFamily string
	// lookup はテストで DNS 解決を差し替えるための hook。nil なら
	// net.DefaultResolver.LookupIPAddr を使う。
	lookup lookupFunc
	// now はテストで proxy 宛て検査のキャッシュと、止まった proxy を試し直す
	// 時刻を進めるための hook。
	now func() time.Time
	// dial はテストで接続を差し替えるための hook。nil なら net.Dialer で張る。
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// logger はテストで proxy の状態のログを受けるための hook。nil なら
	// slog.Default()。
	logger *slog.Logger
	// routes は WithRoutes で渡した経路の一覧。proxyURLs より優先する。
	routes *Routes
	// connectWait はテストで、proxy への CONNECT の 1 つの IP への答えの待ち
	// (connectAttemptTimeout) を縮めるための hook。0 なら既定。
	connectWait time.Duration
	// hostPolicies は連合先ごとの経路と address family (#4510)。nil なら全部既定。
	hostPolicies HostPolicies
}

// lookupFunc resolves host to its IP addresses (signature of
// net.Resolver.LookupIPAddr).
type lookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// WithLookup overrides DNS resolution for both the dial-time and the
// proxy-time checks. A nil fn keeps the default resolver. Test-only: the
// server's tests pass a resolver that counts and refuses every lookup.
//
// **プロセス全体の変数にしない (#3369)。** 照合のテストが名前解決を数えるための口で、
// transport ごとに渡す。本番の組み立ては渡さない。
func WithLookup(fn func(ctx context.Context, host string) ([]net.IPAddr, error)) Option {
	return func(o *transportOptions) { o.lookup = fn }
}

// withConnectWait overrides connectAttemptTimeout. Test-only.
func withConnectWait(d time.Duration) Option {
	return func(o *transportOptions) { o.connectWait = d }
}

// withClock overrides the clock used by the proxy destination cache. Test-only.
func withClock(fn func() time.Time) Option {
	return func(o *transportOptions) { o.now = fn }
}

// withDial overrides how connections are dialed (proxies and direct
// destinations alike), after the SSRF check. Test-only.
func withDial(fn func(ctx context.Context, network, addr string) (net.Conn, error)) Option {
	return func(o *transportOptions) { o.dial = fn }
}

// withLogger overrides the logger for proxy health lines. Test-only.
func withLogger(l *slog.Logger) Option {
	return func(o *transportOptions) { o.logger = l }
}

// Option configures NewSSRFSafeTransport. Use WithProxy to enable forward
// proxy support; pass no options for the default SSRF-safe direct transport.
type Option func(*transportOptions)

// WithProxy wires a forward HTTP proxy and an optional bypass list. proxyURL
// must be a full URL parseable by url.Parse (e.g. http://127.0.0.1:3128). When
// proxyURL is empty the option is a no-op so callers can pass config values
// straight through. bypassHosts is matched as exact equality against the
// request's normalized hostname (lowercase, IDN converted to punycode), which
// mirrors upstream Misskey's `proxyBypassHosts.includes(new URL(url).hostname)`.
func WithProxy(proxyURL string, bypassHosts []string) Option {
	return WithProxies([]string{proxyURL}, bypassHosts)
}

// WithProxies wires several forward proxies, tried in order (#4291). Every
// request goes to the first proxy that is not considered down; a proxy is
// considered down for 30 seconds after a TCP connection to it failed, and is
// tried again after that. A failed TLS handshake with an https proxy does not
// count: such a proxy keeps being tried first, and each request waits for the
// handshake to fail before ProxyFailover resends it through the next proxy.
// When every proxy is down and none is due to be retried yet, the request
// still goes to one of them (the one due to be retried first, and only that
// one even through ProxyFailover) and fails as it would with a single proxy;
// proxies that are due to be retried are tried in order. It never falls back
// to a direct connection. Empty entries are ignored, so WithProxies(nil, ...)
// or WithProxies([]string{""}, ...) is a no-op. bypassHosts applies to every proxy (see WithProxy).
//
// The transport alone switches proxies between requests. To also resend a
// request whose connection to the chosen proxy failed, wrap the transport
// with ProxyFailover.
func WithProxies(proxyURLs []string, bypassHosts []string) Option {
	return func(o *transportOptions) {
		o.proxyURLs = proxyURLs
		o.bypassHosts = bypassHosts
		// 後から渡したほうが効く (WithRoutes を上書きする)。
		o.routes = nil
	}
}

// WithRoutes wires the forward proxies of r (#4304) instead of the list of
// WithProxies, with bypassHosts as in WithProxy. The transport records the health
// of r's proxies, which RouteFailover reads to choose the route of each
// request; wrap the transport with RouteFailover(tr, r).
func WithRoutes(r *Routes, bypassHosts []string) Option {
	return func(o *transportOptions) {
		o.routes = r
		o.bypassHosts = bypassHosts
	}
}

// WithOutgoingAddress binds outbound TCP connections to the given local IP
// (cfg.OutgoingAddress) — useful on multi-NIC hosts where federation should
// originate from a specific source. Empty string is a no-op (kernel picks).
// Invalid IP は warn ログを出してそのまま no-op (起動時 fail-fast より
// best-effort 起動を優先する)。
func WithOutgoingAddress(addr string) Option {
	return func(o *transportOptions) { o.localAddr = addr }
}

// WithAddressFamily restricts DNS resolution / dial path to one address
// family. Accepts "ipv4" / "ipv6" / "dual" (or empty = dual). 不正値は
// dual にフォールバック。upstream Misskey の `outgoingAddressFamily` と
// 同じ semantics で、IPv6 障害のリモートを IPv4 強制で迂回する用途。
func WithAddressFamily(family string) Option {
	return func(o *transportOptions) { o.addressFamily = family }
}

// NewSSRFSafeTransport returns an *http.Transport with a custom DialContext
// that resolves DNS first and rejects connections to private/reserved IPs.
// allowedCIDRs は config.AllowedPrivateNetworks に対応し、明示的に許可する CIDR リスト。
// Functional opts (WithProxy / WithProxies など) で外向き forward proxy 経由を有効化できる。
func NewSSRFSafeTransport(allowedCIDRs []string, opts ...Option) *http.Transport {
	o := transportOptions{}
	for _, fn := range opts {
		fn(&o)
	}

	var allowedNets []*net.IPNet
	for _, cidr := range allowedCIDRs {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		allowedNets = append(allowedNets, ipNet)
	}

	// proxy 設定があれば事前に URL を一度だけ parse する。parse できないものは
	// 飛ばし、1 つも残らなければ proxy 不使用 (direct)。起動時に config が
	// 不正な値を拒否する (internal/config の validateProxyURL) ので、本番で
	// ここに来るのは parse できるものだけ。
	pool := newProxyPool(o.proxyURLs, o.now, o.logger)
	if o.routes != nil {
		// 経路の一覧 (#4304) は、止まったプロキシの記録を RouteFailover と共有
		// する。どの経路を使うかは RouteFailover が先に決めて要求に留める。
		pool = o.routes.pool
	}
	bypass := make(map[string]struct{}, len(o.bypassHosts))
	for _, h := range o.bypassHosts {
		if h == "" {
			continue
		}
		// 照合相手 (リクエストの host) を正規化して比べるので、一覧側も同じ形に
		// そろえる。変換できない値は書かれたまま残す (一致しないだけ)。
		if n, err := proxyDestHost(h); err == nil {
			h = n
		}
		bypass[h] = struct{}{}
	}

	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	// outgoingAddress: 指定があれば本ホストの該当 IP を source として bind
	// する。parse 失敗は warn のみ (操作ミスで全 outbound を止めない方針)。
	if o.localAddr != "" {
		if ip := net.ParseIP(o.localAddr); ip != nil {
			dialer.LocalAddr = &net.TCPAddr{IP: ip}
		} else {
			slog.Warn("safehttp: invalid outgoingAddress, falling back to kernel auto-pick",
				"addr", o.localAddr)
		}
	}

	// outgoingAddressFamily: ipv4/ipv6/dual (空文字 = dual と同義)。
	// resolved IPs を family で絞る dial 側 helper を closure に閉じ込める。
	familyFilter := normalizeFamily(o.addressFamily)

	lookup := o.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}

	dial := dialer.DialContext
	if o.dial != nil {
		dial = o.dial
	}

	// resolve は宛先の名前を、接続してよいアドレスの一覧にする。直接つなぐときと、
	// proxy へ CONNECT するとき (#4509) の両方で使う。
	resolve := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		// DNS解決して実IPを取得。Goのresolverは「nil err + 空slice」を
		// 返さない契約のため、呼び出し元のloopは必ず1回以上実行される。
		ips, err := lookup(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("safehttp: DNS lookup failed for %q: %w", host, err)
		}

		// 連合先ごとの family (#4510) があれば、全体の outgoingAddressFamily の
		// 代わりに使う。prefer-* は絞らず、該当する family を先に試す。
		filter, prefer := familyFilter, ""
		switch hostPolicy(o.hostPolicies, policyHost(host)).Family {
		case HostFamilyIPv4:
			filter = "ipv4"
		case HostFamilyIPv6:
			filter = "ipv6"
		case HostFamilyPreferIPv4:
			filter, prefer = "", "ipv4"
		case HostFamilyPreferIPv6:
			filter, prefer = "", "ipv6"
		}

		// outgoingAddressFamily が ipv4/ipv6 指定なら該当 family で
		// 絞り込み (#496)。dual / 空文字なら全 IP を維持。filter 結果が
		// 0 件になった場合は明示的にエラーを返して曖昧な fallback を
		// 避ける (operator が ipv4 強制したのに AAAA しか無い host 等)。
		if filter != "" {
			// in-place slice filter: ips[:0] が underlying array を共有する
			// が、ips は LookupIPAddr の戻り (毎回新規) で書き込み index は
			// 読み込み index 以下、かつ goroutine 共有もしないので safe。
			filtered := ips[:0]
			for _, ipAddr := range ips {
				if matchFamily(ipAddr.IP, filter) {
					filtered = append(filtered, ipAddr)
				}
			}
			if len(filtered) == 0 {
				return nil, fmt.Errorf("safehttp: no %s address resolved for %q", filter, host)
			}
			ips = filtered
		}

		// 全解決IPがプライベートでないか検証
		for _, ipAddr := range ips {
			if isPrivateIP(ipAddr.IP, allowedNets) {
				return nil, ErrSSRFBlocked
			}
		}
		if prefer != "" {
			ips = orderByFamily(ips, prefer)
		}
		return ips, nil
	}

	var tr *http.Transport
	tr = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// proxy 経由のリクエストでは Transport.Proxy callback の結果に
			// 沿って http.Transport が proxy host:port で DialContext を
			// 呼ぶ。proxy はオペレーターが明示設定したエンドポイントなので
			// proxy への接続自体には SSRF check (private IP 拒否) を適用しない。
			// 宛先ホストの検査は tr.Proxy の callback が proxy へ渡す前に行い、
			// https の宛先は、CONNECT を書き換えるときにもう一度解決して検査した
			// IP にだけつなぐ (#4509、proxy_connect.go)。bypass 経路や
			// proxy 未指定の direct dial には従来通りここで SSRF を適用する。
			// proxy への接続の成否は、どの proxy を使うかの判断に使う (#4291)。
			if pool != nil {
				if ep, ok := pool.endpointByAddr(addr); ok {
					open := pool.openProxy(ep, dial, network, func() *tls.Config { return tr.TLSClientConfig })
					conn, err := open(ctx)
					if err != nil {
						return nil, err
					}
					if ep.pinsConnect() {
						conn = newPinnedConnectConn(ctx, conn, open, resolve, o.connectWait)
					}
					return &routedConn{Conn: conn, route: RouteNameProxy(addr)}, nil
				}
			}

			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("safehttp: invalid address %q: %w", addr, err)
			}

			ips, err := resolve(ctx, host)
			if err != nil {
				return nil, err
			}

			// 検証済みIPで接続（最初に成功したものを使う）
			for _, ipAddr := range ips {
				target := net.JoinHostPort(ipAddr.IP.String(), port)
				conn, dialErr := dial(ctx, network, target)
				if dialErr == nil {
					// 経路ごとの数 (#4358) のために、接続に経路の印を付ける。
					return &routedConn{Conn: conn, route: RouteNameDirect}, nil
				}
				err = dialErr
			}
			return nil, err
		},
		// idle の接続の全体の上限。この Transport を単独で使う呼び出し元の既定。
		// 外向きを全経路で共有する internal/server の outboundTransport は、
		// 多数のホストへ行く経路 (media proxy、URL プレビュー、webhook) と配送が
		// 同じ枠を取り合うので、そちらで上げている (#3591)。
		MaxIdleConns: 100,
		// 下の MaxIdleConnsPerHost と HTTP2 の ping は、ここで作る全ての Transport
		// に効く (共有の outboundTransport のほか、backup daemon、webpush の既定、
		// remote_stats、emojimeta、oauth_transport、media proxy と URL プレビューの
		// constructor)。どれも外向きの取得で、接続を使い回して困るものは無い。
		//
		// 同じ相手に残しておく idle の接続の数。net/http の既定は 2 で、配送の
		// worker (deliver queue の既定 16 本、mkqdriver の defaultQueueConcurrency)
		// が同じ shared inbox へ並んで送ると、返した接続のうち 2 本を超える分が
		// 捨てられ、HTTP/1.1 の相手には毎回 TCP + TLS の握手と DNS の問い合わせを
		// やり直していた (16 並列 800 回で握手が約 250 回、TestNewSSRFSafeTransport_
		// ReusesConnectionsUnderParallelDelivery、#3591)。
		// 32 は deliver の 16 本に、同じ Transport を共有する inbox 側の取得
		// (inbox の既定 16 本が actor / object を同じ相手から引く) を足した数。
		// 全体の上限は MaxIdleConns (この Transport の既定は 100 本、共有の
		// outboundTransport は 512 本) で、使わなければ IdleConnTimeout で閉じる。
		//
		// MaxConnsPerHost は付けない。付けると上限を超えた要求が接続の空きを
		// 待って並び、遅い相手 1 つに worker が張り付いて配送全体が詰まる。
		// 同時に張る本数は worker の数で既に抑えられている。
		//
		// 使い回しても SSRF の検査は弱まらない。ただし、どこで検査しているかは
		// 経路で違う。
		//
		//   - 直接つなぐ場合 (proxy 無し、または bypass): 検査は DialContext で
		//     接続を張るときに行う。使い回すのは検査を通った IP への接続だけで、
		//     使い回しの単位は scheme + 宛先の host:port なので、別の名前は必ず
		//     DialContext を通る。名前の解決が後から変わっても、idle の接続が
		//     残る間 (最大 IdleConnTimeout) は古い IP へ送る。これは使い回しを
		//     している以上どの値でも同じで、新しく張る接続は必ず検査される
		//   - forward proxy 経由の場合: http:// の宛先は、宛先が違っても同じ
		//     proxy への接続を使い回す (net/http の connectMethod.key() は、
		//     proxy が http/https で宛先が http のとき宛先を鍵に含めない)。この
		//     ときは DialContext を通らないので、安全なのは下の tr.Proxy の
		//     callback がリクエストごとに宛先を検査しているから。https:// の
		//     宛先は CONNECT のトンネルが宛先ごとに分かれる
		//
		// どちらもテストで固定している (conn_reuse_test.go)。
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		// http.DefaultTransport と同様に HTTP/2 negotiation を有効にする。
		// 既定の *http.Transport{} ではデフォルト false のため、AP fetch が
		// HTTP/1.1 のみに退化するのを避ける (#323 Devin review)。
		ForceAttemptHTTP2: true,
		// HTTP/2 の接続が黙って切れたとき (相手や途中の NAT / LB が RST を
		// 返さずに落とした) に、それを見つけて閉じるための ping。要求がタイム
		// アウトしても net/http は stream を閉じるだけで接続は捨てないので、
		// 設定しないと、新しい要求も死んだ接続に載り続け、各 client のタイム
		// アウトまで待って失敗し続ける。外向きの Transport を全経路で共有した
		// (#3591) ので、1 本が死ぬと、その相手への AP・webfinger・添付の確認・
		// media proxy がまとめて止まる。
		//
		// 15 秒なにも届かなければ ping を送り、10 秒で応答が無ければ閉じる
		// (最大 25 秒で捨て、次の要求からは張り直す)。client のタイムアウトは
		// 3 秒 (添付の確認の context) から 60 秒まであり、短い経路では ping より
		// 先に個々の要求が切れる。ping が守るのは「その後の要求が同じ死んだ接続
		// に載り続けること」で、一番効くのは client にタイムアウトの無い経路
		// (router の NewOfficialDetector は outboundClient(safehttp.PurposeOther, 0) で、時間は要求ごと
		// の context でしか掛けない)。idle の h2 接続には IdleConnTimeout (90 秒)
		// まで 15 秒ごとに ping が出るが、frame 1 つなので費用は無視できる。
		// HTTP/1.1 の接続には効かない (要求ごとに応答を待つので、黙って切れた
		// 接続はその要求の失敗で捨てられる)。
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 15 * time.Second,
			PingTimeout:     10 * time.Second,
		},
	}
	if pool != nil {
		// upstream Misskey の HttpRequestService.getAgentByUrl と同じく
		// proxyBypassHosts に含まれる hostname (exact match) は proxy を
		// 経由せず direct で出す。それ以外は proxy に CONNECT/forward。
		//
		// proxy へ渡すリクエストは mk-go 側で dial しないので DialContext の
		// SSRF check が宛先に効かない。放置すると drive/files/upload-from-url
		// や URL preview に渡された http://169.254.169.254/ などが proxy 経由で
		// 内部へ届くため、proxy を返す前に宛先を同じ判定 (allowedPrivateNetworks
		// 込み) で検査する。Transport.Proxy は redirect 後の各リクエストでも
		// 呼ばれるので、redirect 先も同じく検査される。
		//
		// https の宛先は、CONNECT を書き換えるときに名前を解決し直し、検査した
		// IP へだけ CONNECT する (#4509、proxy_connect.go)。proxy は名前を引かない
		// ので、ここで検査した後に DNS の応答を内部 IP へ切り替えられても
		// (DNS rebinding) 届かない。**http:// の宛先と socks5 の proxy には窓が
		// 残る** — proxy が宛先ホスト名を自分で解決するため。proxy 側でも内部宛て
		// を拒否する設定にすることを docs で求めている。
		//
		// **host は net/http が dial する形 (idna.Lookup) に揃えてから扱う。**
		// Unicode の IDN をそのまま pure-Go resolver に渡すと必ず解決に失敗し、
		// proxy 設定時は IDN の URL が常に取得できなくなる。bypass の照合も
		// 同じ正規化の後に行う (upstream も `new URL().hostname` で照合する)。
		//
		// **宛先の検査は proxy を選ぶ前に行う (#4291)。** どの proxy を選んでも、
		// 送り直しで次の proxy を選んでも、同じ検査を通った宛先だけが渡る。
		// bypass 以外で nil を返すと direct になるので、proxy を選べないときも
		// エラーにする (proxyFor)。
		cache := newProxyCheckCache(o.now)
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			host, err := proxyDestHost(req.URL.Hostname())
			if err != nil {
				return nil, err
			}
			if _, ok := bypass[host]; ok {
				traceChosenRoute(req.Context(), RouteNameDirect)
				return nil, nil
			}
			// 連合先ごとの経路が direct なら、proxyBypassHosts と同じく直接つなぐ
			// (#4510)。宛先の検査は DialContext が直接の接続と同じく行う。
			if hostPolicy(o.hostPolicies, host).Route == HostRouteDirect {
				logHostRoute(o.logger, host, HostRouteDirect)
				traceChosenRoute(req.Context(), RouteNameDirect)
				return nil, nil
			}
			if !cache.fresh(host) {
				if err := checkProxiedHost(req.Context(), lookup, host, allowedNets); err != nil {
					return nil, err
				}
				cache.store(host)
			}
			u, err := pool.proxyFor(req)
			if err == nil {
				traceChosenRoute(req.Context(), RouteNameProxy(proxyDialAddr(u)))
			}
			return u, err
		}
	} else {
		// プロキシの無い構成でも、経路ごとの数 (#4358) で「直接」と数えるために
		// Proxy を置く。nil を返すので、Proxy が無いときと同じく直接つなぐ。
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			traceChosenRoute(req.Context(), RouteNameDirect)
			return nil, nil
		}
	}
	return tr
}

// proxyDestHost normalizes a request hostname the way net/http does before
// dialing (lowercase; non-ASCII names through idna.Lookup), so the proxy-time
// check, the bypass list and the connection all see the same name.
func proxyDestHost(host string) (string, error) {
	lower := strings.ToLower(host)
	for i := 0; i < len(lower); i++ {
		if lower[i] >= 0x80 {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return "", fmt.Errorf("safehttp: invalid destination host %q: %w", host, err)
			}
			return ascii, nil
		}
	}
	return lower, nil
}

// proxyCheckTTL bounds how long a destination that passed checkProxiedHost is
// trusted without resolving it again.
//
// proxy 経由では keep-alive の接続があっても Transport.Proxy が**リクエスト
// ごとに**呼ばれるので、キャッシュしないと毎回 DNS を引く。30 秒の間は前回の
// 判定を使う。**DNS rebinding の窓はこれで実質広がらない** — https の宛先は
// CONNECT のときに解決し直して検査した IP へつなぐ (#4509) ので、この判定には
// 頼らない。http:// の宛先と socks5 の proxy は proxy が宛先を自分で解決し直す
// ので、ここで検査した直後に応答を内部 IP へ切り替えられる窓は元から残っており
// (docs で proxy 側の拒否設定を求めている)、TTL の短い応答を使う攻撃者にとって
// 30 秒の差は意味を持たない。通過した結果だけを覚え、拒否は覚えない。
const proxyCheckTTL = 30 * time.Second

// proxyCheckCacheMax caps the number of remembered hosts. When full the cache
// is cleared rather than evicting individually (the cost is only extra lookups).
const proxyCheckCacheMax = 1024

type proxyCheckCache struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]time.Time
}

func newProxyCheckCache(now func() time.Time) *proxyCheckCache {
	if now == nil {
		now = time.Now
	}
	return &proxyCheckCache{now: now, m: make(map[string]time.Time)}
}

func (c *proxyCheckCache) fresh(host string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	exp, ok := c.m[host]
	if !ok {
		return false
	}
	if !c.now().Before(exp) {
		delete(c.m, host)
		return false
	}
	return true
}

func (c *proxyCheckCache) store(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= proxyCheckCacheMax {
		c.m = make(map[string]time.Time)
	}
	c.m[host] = c.now().Add(proxyCheckTTL)
}

// checkProxiedHost validates the destination host of a request that is about
// to be handed to the forward proxy. A literal IP is checked as-is; a hostname
// is resolved and every returned address must pass isPrivateIP. Resolution
// failure is treated as a block (fail closed) because the destination cannot
// be verified.
func checkProxiedHost(ctx context.Context, lookup lookupFunc, host string, allowedNets []*net.IPNet) error {
	if host == "" {
		return fmt.Errorf("safehttp: empty destination host: %w", ErrSSRFBlocked)
	}
	// inet_aton 形式の数値表記 (`0x7f.1` / `2130706433` / `127.1` / `0177.0.0.1`)
	// は net.ParseIP が IP と認めないので、ここでは名前として解決に回る。手元の
	// resolver が search domain 経由などで外部アドレスを返すと検査を通り、proxy
	// 側の getaddrinfo が 127.0.0.1 と解釈して内部へ届きうる。WHATWG URL は最後の
	// ラベルが数値のものを IPv4 として解釈するので、それに合わせて「数値で終わる
	// のに厳密な dotted-quad ではない」host は渡さない。
	if endsInNumber(host) && net.ParseIP(host) == nil {
		return fmt.Errorf("safehttp: non-canonical numeric host %q: %w", host, ErrSSRFBlocked)
	}
	// outgoingAddressFamily の絞り込みはここでは掛けない。http:// の宛先と
	// socks5 の proxy では、実際にどの family で接続するかは proxy 側が決めるので、
	// 解決された全アドレスを検査するほうが安全側になる。https の宛先は CONNECT の
	// ときに、絞った後の IP を検査してつなぐ (#4509)。
	ips, err := lookup(ctx, host)
	if err != nil {
		// 手元で解決できない宛先は検証できないので proxy に渡さない。proxy だけが
		// 名前解決できる構成 (閉域網など) ではこれが挙動変更になるが、未検証の
		// 宛先を送るより安全側に倒す。
		return fmt.Errorf("safehttp: DNS lookup failed for %q: %w", host, err)
	}
	for _, ipAddr := range ips {
		if isPrivateIP(ipAddr.IP, allowedNets) {
			return ErrSSRFBlocked
		}
	}
	return nil
}

// endsInNumber reports whether host's last label (ignoring one trailing dot)
// is a number in the WHATWG URL sense: decimal digits, or `0x` followed by hex
// digits (possibly none). Such a host is parsed as an IPv4 address by WHATWG
// URL and by inet_aton, whatever its other labels are.
func endsInNumber(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if host == "" || strings.Contains(host, ":") {
		return false
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if last == "" {
		return false
	}
	if strings.HasPrefix(last, "0x") || strings.HasPrefix(last, "0X") {
		for _, c := range last[2:] {
			if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				return false
			}
		}
		return true
	}
	for _, c := range last {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// normalizeFamily lowercases and validates the family string. Returns
// "ipv4" / "ipv6" for valid filters, or "" for dual / empty / unrecognized
// values (treat as no-filter, matching upstream Misskey behaviour).
func normalizeFamily(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ipv4":
		return "ipv4"
	case "ipv6":
		return "ipv6"
	}
	return ""
}

// matchFamily reports whether ip belongs to the requested address family.
// IPv4-mapped IPv6 (::ffff:x.x.x.x) は IPv4 として扱う (Go の resolver は
// 4-in-6 形式で返すことがあり、operator の意図に合致するように)。
func matchFamily(ip net.IP, family string) bool {
	if v4 := ip.To4(); v4 != nil {
		return family == "ipv4"
	}
	return family == "ipv6"
}

// isPrivateIP returns true if ip falls within a private/reserved range
// and is NOT covered by any of the allowedNets exceptions.
func isPrivateIP(ip net.IP, allowedNets []*net.IPNet) bool {
	// IPv4-mapped IPv6 (::ffff:x.x.x.x) の中身を取り出してIPv4として判定する。
	// upstream Misskey (ipaddr.js range='ipv4Mapped') は public 埋め込みも含め
	// ::ffff:0:0/96 を一律遮断するが、mk-go は埋め込み v4 を IPv4 レンジで評価する
	// ため private 埋め込み (::ffff:127.0.0.1 等) は遮断しつつ public 埋め込み
	// (::ffff:8.8.8.8) は許可する。dial 先 IP は public で内部到達しないため SSRF 的
	// には完全かつ upstream の over-block より精密、という意図的な divergence。
	// なお RFC6145 (0:0:0:0:ffff:0:0:0/96) や NAT64 (64:ff9b::/96) は To4() では
	// 展開されないため privateRanges 側で明示遮断している。
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}

	// allowedNets に含まれるIPは許可
	for _, allowed := range allowedNets {
		if allowed.Contains(ip) {
			return false
		}
	}

	// プライベート/予約済みレンジに含まれるか判定
	for _, r := range privateRanges {
		if r.Contains(ip) {
			return true
		}
	}
	return false
}
