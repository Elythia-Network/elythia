package safehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// ErrOutsidePrivateRoute is returned by the direct transport of
// NewPrivateRoute when the destination does not resolve only into the allowed
// networks at the time of dialing.
var ErrOutsidePrivateRoute = errors.New("safehttp: destination is outside the allowed private networks")

// NewPrivateRoute returns a RoundTripper that sends a request straight to its
// destination when the destination resolves only into networks (CIDRs), and
// every other request to fallback (#4505).
//
// 自前で立てた内部のサービス (翻訳の LibreTranslate など) へ、そのサービスに
// 限って届かせるためのもの。allowedPrivateNetworks は外向きの全部 (連合の取得や
// URL のプレビュー) に効くので、そこへ入れずに済ませる。
//
// **直結の経路は、接続のたびに名前を解決し直し、全部が networks の中のとき
// だけつなぐ。** 経路を選んだ後に名前の向き先が変わっても (DNS rebinding)、
// 範囲の外の内部の宛先へも、公開の宛先へも (プロキシを通さずに送信元の IP を
// 出して) つながない。範囲の外へ向いたら ErrOutsidePrivateRoute で失敗する。
//
// networks が空なら fallback をそのまま返す。CIDR として読めない要素があれば
// エラーを返す (設定の誤りを黙って捨てない)。
func NewPrivateRoute(networks []string, fallback http.RoundTripper, opts ...Option) (http.RoundTripper, error) {
	nets, err := parseNetworks(networks)
	if err != nil {
		return nil, err
	}
	if len(nets) == 0 {
		return fallback, nil
	}
	o := transportOptions{}
	for _, fn := range opts {
		fn(&o)
	}
	lookup := o.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	dial := o.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	r := &privateRoute{nets: nets, lookup: lookup, fallback: fallback}
	r.direct = &http.Transport{
		// 環境変数のプロキシも使わない (内部の宛先へ直接つなぐための経路)
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("safehttp: invalid address %q: %w", addr, err)
			}
			ips, ok := r.resolveInside(ctx, host)
			if !ok {
				return nil, fmt.Errorf("%w: %q", ErrOutsidePrivateRoute, host)
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return r, nil
}

func parseNetworks(networks []string) ([]*net.IPNet, error) {
	nets := make([]*net.IPNet, 0, len(networks))
	for _, cidr := range networks {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("safehttp: invalid network %q: %w", cidr, err)
		}
		nets = append(nets, n)
	}
	return nets, nil
}

type privateRoute struct {
	nets     []*net.IPNet
	lookup   lookupFunc
	direct   *http.Transport
	fallback http.RoundTripper
}

// resolveInside resolves host (or reads it as an IP literal) and reports
// whether every address is inside the networks.
func (r *privateRoute) resolveInside(ctx context.Context, host string) ([]net.IP, bool) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, r.inside(ip)
	}
	addrs, err := r.lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, false
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if !r.inside(a.IP) {
			return nil, false
		}
		ips = append(ips, a.IP)
	}
	return ips, true
}

func (r *privateRoute) inside(ip net.IP) bool {
	for _, n := range r.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// RoundTrip chooses the route of one request. A redirect is a new request and
// is routed again.
func (r *privateRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, ok := r.resolveInside(req.Context(), req.URL.Hostname()); ok {
		return r.direct.RoundTrip(req)
	}
	// 範囲の外 (と、名前を解決できなかったもの) は、いつもの経路 (SSRF の守りと
	// プロキシ) に任せる。そこで内部の宛先は断られる
	return r.fallback.RoundTrip(req)
}
