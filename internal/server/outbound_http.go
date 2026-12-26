package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/safehttp"
)

// outboundOpts returns the safehttp options shared across every outbound
// HTTP client that talks to arbitrary remote hosts (AP federation, media
// proxy, URL preview, webhook delivery, Web Push, captcha siteverify, etc.).
//
// 新規 outbound HTTP client はすべてこの helper を経由させ、operator が
// config.proxy (proxies) / outgoingAddress / outgoingAddressFamily を設定
// したときに origin IP 漏洩経路が無くなるようにする (#638)。
func (s *Server) outboundOpts() []safehttp.Option {
	proxies := safehttp.WithProxies(s.config.OutboundProxies(), s.config.ProxyBypassHosts)
	if routes := s.outboundRoutes(); routes != nil {
		proxies = safehttp.WithRoutes(routes, s.config.ProxyBypassHosts)
	}
	return []safehttp.Option{
		proxies,
		safehttp.WithOutgoingAddress(s.config.OutgoingAddress),
		safehttp.WithAddressFamily(s.config.OutgoingAddressFamily),
		// nil なら既定の resolver のまま (本番)。
		safehttp.WithLookup(s.outboundLookup),
		s.outboundHostPolicyOption(),
	}
}

// outboundRoutes returns the order of the outbound routes when `proxies`
// names the relay Worker (#4304), and nil otherwise.
//
// 世代ごとに 1 つ作り、外向きの Transport (共有、プラグイン、診断、OAuth) で
// 共有する。止まったプロキシの記録を Transport ごとに分けると、止まった経路を
// Transport ごとに踏み直すため。中継 Worker 自体は outboundRelay が作る。
func (s *Server) outboundRoutes() *safehttp.Routes {
	s.outboundRoutesOnce.Do(func() {
		// 中継 Worker を使わない構成でも、プロキシがあれば経路の並びを作る
		// (#4358)。止まったプロキシの記録を全部の Transport で共有し、管理画面に
		// 経路の状態として出すため。プロキシが無ければ作らない (全部直接)。
		if !s.config.UsesWorkersRelay() && len(s.config.OutboundProxies()) == 0 {
			return
		}
		routes, err := safehttp.NewRoutes(s.config.OutboundRoutes(), s.outboundHostPolicyOption())
		if err != nil {
			// 設定の検査 (internal/config) を通った値では起きない。起きたら
			// プロキシだけで送る (outboundOpts は WithProxies に戻る)。
			slog.Error("outbound: cannot use the routes with the relay worker; using the forward proxies only", "error", err)
			return
		}
		s.outboundRoutesV = routes
	})
	return s.outboundRoutesV
}

// outboundRelay returns the relay Worker route (#4304), or nil when it is not
// used or cannot be built.
func (s *Server) outboundRelay() *safehttp.WorkersRelay {
	s.outboundRelayOnce.Do(func() {
		if routes := s.outboundRoutes(); routes == nil || !routes.HasRelay() {
			return
		}
		relay, err := s.newWorkersRelay()
		if err != nil {
			slog.Error("outbound: cannot use the relay worker; using the forward proxies only", "error", err)
			return
		}
		s.outboundRelayV = relay
	})
	return s.outboundRelayV
}

// newWorkersRelay builds the relay Worker route of the config.
//
// Worker への接続には、宛先と同じ外向きの設定 (outgoingAddress など) を使う。
// viaProxy のときだけプロキシを通す。既定では通さない: プロキシが止まったときの
// 代わりの経路なので、同じプロキシに頼ると一緒に止まる。通すときは、止まった
// プロキシの記録を宛先への経路と共有する (outboundOpts の WithRoutes)。
func (s *Server) newWorkersRelay() (*safehttp.WorkersRelay, error) {
	relayOpts := s.outboundOpts()
	if !s.config.WorkersRelay.ViaProxy {
		relayOpts = append(s.outboundOpts(), safehttp.WithProxies(nil, nil))
	}
	var tr http.RoundTripper = safehttp.NewSSRFSafeTransport(s.config.AllowedPrivateNetworks, relayOpts...)
	if s.config.WorkersRelay.ViaProxy && len(s.config.OutboundProxies()) >= 2 {
		tr = safehttp.ProxyFailover(tr)
	}
	purposes := make([]safehttp.Purpose, len(s.config.WorkersRelay.Purposes))
	for i, p := range s.config.WorkersRelay.Purposes {
		purposes[i] = safehttp.Purpose(p)
	}
	preferFor := make([]safehttp.Purpose, len(s.config.WorkersRelay.PreferFor))
	for i, p := range s.config.WorkersRelay.PreferFor {
		preferFor[i] = safehttp.Purpose(p)
	}
	var counter safehttp.RelayDailyCounter
	if s.redis != nil && s.redis.Default != nil {
		counter = &redisRelayCounter{rdb: s.redis.Default, prefix: s.config.Redis.KeyPrefix()}
	}
	return safehttp.NewWorkersRelay(safehttp.WorkersRelayConfig{
		Endpoint:               s.config.WorkersRelay.Endpoint,
		Secrets:                s.config.WorkersRelay.Secrets,
		Purposes:               purposes,
		PreferFor:              preferFor,
		DailyLimit:             s.config.WorkersRelay.DailyLimit,
		Counter:                counter,
		Transport:              tr,
		AllowedPrivateNetworks: s.config.AllowedPrivateNetworks,
		BypassHosts:            s.config.ProxyBypassHosts,
		Lookup:                 s.outboundLookup,
		Disabled:               s.workersRelayDisabled,
	})
}

// redisRelayCountTTL is how long the count of one day is kept.
const redisRelayCountTTL = 72 * time.Hour

// redisRelayCounter counts the requests sent to the relay Worker per UTC day
// in Redis, so that every process of the server shares the count.
type redisRelayCounter struct {
	rdb    *redis.Client
	prefix string
}

func (c *redisRelayCounter) key(day string) string {
	return c.prefix + "workersRelay:count:" + day
}

// Incr implements safehttp.RelayDailyCounter.
func (c *redisRelayCounter) Incr(ctx context.Context, day string) (int64, error) {
	key := c.key(day)
	var incr *redis.IntCmd
	_, err := c.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		incr = p.Incr(ctx, key)
		p.Expire(ctx, key, redisRelayCountTTL)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return incr.Val(), nil
}

// newOutboundTransport builds a fresh SSRF-safe *http.Transport with the
// shared outbound options applied. allowedPrivateNetworks
// (config.AllowedPrivateNetworks) で開発時の self-loop だけを明示的に許可できる。
func (s *Server) newOutboundTransport() *http.Transport {
	return safehttp.NewSSRFSafeTransport(s.config.AllowedPrivateNetworks, s.outboundOpts()...)
}

// outboundTransport returns the process-wide SSRF-safe *http.Transport that
// every outbound client built by outboundClient shares.
//
// **用途ごとに Transport を作らない (#3591)。** Transport が接続のプールの
// 単位なので、別々に作ると同じ相手への接続を共有できず、新しいリモートの
// 利用者を解決するだけで webfinger・actor の取得・添付の確認がそれぞれ TLS の
// 握手をしていた。共有できるのは、外向きの全経路が同じ設定 (allowedPrivate
// Networks、proxy と bypass、outgoingAddress、outgoingAddressFamily、TLS は
// 既定) で作っているから。用途ごとに違うのはタイムアウトとリダイレクトの扱い
// だけで、どちらも http.Client の側に持つ。
//
// 設定の違う Transport が要る経路 (例: 管理者が指定した内向きの summaly proxy、
// OAuth の discovery の testMode) はここを通さず、自分で作ったままにする。
// 返した Transport を書き換えてはいけない (全経路に効いてしまう)。
func (s *Server) outboundTransport() *http.Transport {
	s.outboundTrOnce.Do(func() {
		tr := s.newOutboundTransport()
		// idle の接続の全体の上限を、safehttp の既定 (100) から上げる。共有した
		// ので、多数のホストへ行く経路 (media proxy、URL プレビュー、webhook)
		// と配送・AP の取得が 1 つの枠を取り合い、100 本では配送の idle の接続が
		// 古いものから追い出される。512 は、1 ホストあたり 32 本
		// (MaxIdleConnsPerHost) を、配送の worker の数 (deliver の既定 16) の
		// ホストへ同時に持てる数 (32 x 16)。idle の接続は使わなければ
		// IdleConnTimeout (90 秒) で閉じるので、常に 512 本を持つわけではない。
		tr.MaxIdleConns = outboundMaxIdleConns
		s.outboundTr = tr
	})
	return s.outboundTr
}

// outboundMaxIdleConns is the idle-connection cap of the shared outbound
// transport (see outboundTransport).
const outboundMaxIdleConns = 512

// withProxyFailover returns rt wrapped with safehttp.ProxyFailover when two or
// more forward proxies are configured, and rt itself otherwise.
//
// プロキシへの接続で失敗した要求を、次のプロキシで送り直す (#4291)。プロキシが
// 1 つ以下なら送り直す先が無く、重ねても動きは変わらないので重ねない。
//
// client の Transport は、用途の印と数える層 (countAs、#4303) を重ねるので、
// どの構成でも *http.Transport ではない。net/http は Transport が *http.Transport
// でないと、Timeout の付いた要求ごとに時間切れを見張る goroutine と timer を 1 つ
// ずつ立てる (setRequestCancel)。動きは同じで、増えるのは要求 1 件あたりの
// goroutine の起動だけなので、相手との往復に比べて小さいとして受け入れた。
func (s *Server) withProxyFailover(rt http.RoundTripper) http.RoundTripper {
	if routes := s.outboundRoutes(); routes != nil && routes.HasRelay() {
		// 中継 Worker を含む経路の一覧 (#4304)。プロキシが 1 つでも、中継へ
		// 送り直す先がある。中継を作れなければ ProxyFailover と同じに動く。
		return safehttp.RouteFailover(rt, routes, s.outboundRelay())
	}
	if len(s.config.OutboundProxies()) < 2 {
		return rt
	}
	return safehttp.ProxyFailover(rt)
}

// outboundRoundTripper returns the shared outbound transport with proxy
// failover when configured, below the counting layer. Clients and callers
// that send requests use outboundRoundTripperFor instead, so that their
// requests are counted (#4303).
func (s *Server) outboundRoundTripper() http.RoundTripper {
	s.outboundRTOnce.Do(func() {
		s.outboundRT = s.withProxyFailover(s.outboundTransport())
	})
	return s.outboundRT
}

// outboundRequestCounter returns the counter of the outbound requests of this
// generation (#4303).
func (s *Server) outboundRequestCounter() *safehttp.RequestCounter {
	s.outboundRequestsOnce.Do(func() {
		s.outboundRequests = &safehttp.RequestCounter{}
	})
	return s.outboundRequests
}

// countAs returns rt wrapped so that its requests are counted, under purpose
// unless the request's context already carries one.
//
// 印を付ける層を外側に置く。数える層は、内側で印を読む。
func (s *Server) countAs(purpose safehttp.Purpose, rt http.RoundTripper) http.RoundTripper {
	return safehttp.TagPurpose(s.outboundRequestCounter().Wrap(rt), purpose)
}

// outboundRoundTripperFor returns the shared outbound transport as the
// clients of purpose use it: with proxy failover when configured, counted,
// and tagged with purpose. Hand this, not outboundTransport, to code that only
// needs an http.RoundTripper. The same value is returned for the same
// purpose.
func (s *Server) outboundRoundTripperFor(purpose safehttp.Purpose) http.RoundTripper {
	s.outboundByPurposeOnce.Do(func() {
		rt := s.outboundRoundTripper()
		s.outboundByPurpose = make(map[safehttp.Purpose]http.RoundTripper, len(safehttp.Purposes))
		for _, p := range safehttp.Purposes {
			s.outboundByPurpose[p] = s.countAs(p, rt)
		}
	})
	if rt, ok := s.outboundByPurpose[purpose]; ok {
		return rt
	}
	return s.outboundByPurpose[safehttp.PurposeOther]
}

// outboundClient builds an SSRF-safe http.Client for requests of purpose with
// the requested timeout on top of the shared outbound transport.
//
// 用途を引数で必ず受ける (#4303)。付け忘れた経路が other に紛れないよう、
// 既定の値を持たせない。
func (s *Server) outboundClient(purpose safehttp.Purpose, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: s.outboundRoundTripperFor(purpose),
	}
}

// isolatedOutboundClient builds an SSRF-safe http.Client on its own
// transport, for callers that hand the client to code outside the server.
// Its requests are counted as PurposeOther.
//
// プラグインに渡す client は Transport ごと外へ出る。プラグインは
// セキュリティ境界ではないが、型アサーションで Transport を書き換えられると
// 連合の配送や取得にまで効いてしまうので、共有の Transport を渡さない。
func (s *Server) isolatedOutboundClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: s.countAs(safehttp.PurposeOther, s.withProxyFailover(s.newOutboundTransport())),
	}
}

// diagnosticOutboundClient builds an SSRF-safe http.Client that dials a new
// connection for every request, for connectivity diagnosis. Its requests are
// counted as PurposeOther.
//
// 疎通の診断 (#3055) が配送の idle の接続を使い回すと、相手の DNS や証明書が
// 直前に壊れていても、張ってあった接続で通って「接続できる」と出てしまう
// (#3591 のレビュー)。診断は毎回、名前の解決・SSRF の検査・TLS の握手から
// やり直す。
func (s *Server) diagnosticOutboundClient(timeout time.Duration) *http.Client {
	tr := s.newOutboundTransport()
	tr.DisableKeepAlives = true
	return &http.Client{
		Timeout:   timeout,
		Transport: s.countAs(safehttp.PurposeOther, s.withProxyFailover(tr)),
	}
}

// apHTTPTimeout is the timeout of the ActivityPub fetches (apClients).
const apHTTPTimeout = 30 * time.Second

// apDeliverTimeout is the timeout of one ActivityPub delivery (apClients).
//
// 応答の遅い相手が deliver の worker を塞ぐ時間の上限になる (#4585)。本家は 5 秒。
// 5〜10 秒かかっても届いている相手を失敗に変えないように、それより長くしている。
const apDeliverTimeout = 10 * time.Second

// apClients builds the ActivityPub client of the fetches and the one of the
// deliveries (#4303).
//
// AP の client のメソッドは ctx を取らないので、1 つの client では配送と取得を
// 分けて数えられない。client を分け、配送の client は DeliverProcessor だけに
// 渡す。Transport は共有のものなので、接続のプールは今と同じく両方で使い回す。
func (s *Server) apClients() (fetch, deliver *activitypub.Client) {
	fetch = activitypub.NewClient(s.outboundClient(safehttp.PurposeFetch, apHTTPTimeout), s.config.UserAgent)
	deliver = activitypub.NewClient(s.outboundClient(safehttp.PurposeDeliver, apDeliverTimeout), s.config.UserAgent)
	return fetch, deliver
}
