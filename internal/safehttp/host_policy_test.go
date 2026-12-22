package safehttp

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mapPolicies is HostPolicies backed by a map.
type mapPolicies map[string]HostPolicy

func (m mapPolicies) HostPolicy(host string) HostPolicy { return m[host] }

// directRig is a transport that connects directly (no proxy). Every address
// it dials reaches one test server, and the addresses are recorded.
type directRig struct {
	tr   *http.Transport
	port string

	mu     sync.Mutex
	dialed []string
}

func newDirectRig(t *testing.T, family string, policies HostPolicies, ips ...string) *directRig {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)
	r := &directRig{port: port}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		out := make([]net.IPAddr, len(ips))
		for i, s := range ips {
			out[i] = net.IPAddr{IP: net.ParseIP(s)}
		}
		return out, nil
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		r.mu.Lock()
		r.dialed = append(r.dialed, addr)
		r.mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	r.tr = NewSSRFSafeTransport([]string{"127.0.0.0/8", "2001:db8::/32"},
		WithLookup(lookup), withDial(dial), WithAddressFamily(family), WithHostPolicies(policies))
	t.Cleanup(r.tr.CloseIdleConnections)
	return r
}

// get requests host and returns the addresses dialed for it.
func (r *directRig) get(t *testing.T, host string) []string {
	t.Helper()
	r.mu.Lock()
	r.dialed = nil
	r.mu.Unlock()
	// 毎回新しい接続を張らせる (使い回すと dial を通らない)。
	r.tr.CloseIdleConnections()
	code, err := doGet(&http.Client{Transport: r.tr, Timeout: 5 * time.Second}, "http://"+host+":"+r.port+"/")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dialed...)
}

// ipv4 のホストへは、AAAA があっても IPv4 でしかつながない。ipv6 はその逆。
// 設定の無いホストは、サーバー全体の設定 (ここでは両方、解決の順) のまま。
func TestHostPolicy_FamilyOfDirectConnections(t *testing.T) {
	r := newDirectRig(t, "", mapPolicies{
		"v4.example": {Family: HostFamilyIPv4},
		"v6.example": {Family: HostFamilyIPv6},
	}, "2001:db8::1", "127.0.0.1")

	assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.get(t, "v4.example"))
	assert.Equal(t, []string{"[2001:db8::1]:" + r.port}, r.get(t, "v6.example"))
	assert.Equal(t, []string{"[2001:db8::1]:" + r.port}, r.get(t, "plain.example"), "設定の無いホストは解決の順")
}

// ホストの設定は、サーバー全体の outgoingAddressFamily より優先する。設定の無い
// ホストには全体の設定が効く。
func TestHostPolicy_FamilyOverridesTheServerWideSetting(t *testing.T) {
	r := newDirectRig(t, "ipv4", mapPolicies{
		"v6.example":     {Family: HostFamilyIPv6},
		"prefer.example": {Family: HostFamilyPreferIPv6},
	}, "127.0.0.1", "2001:db8::1")

	assert.Equal(t, []string{"[2001:db8::1]:" + r.port}, r.get(t, "v6.example"))
	assert.Equal(t, []string{"[2001:db8::1]:" + r.port}, r.get(t, "prefer.example"), "prefer は全体の ipv4 で絞らない")
	assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.get(t, "plain.example"))
}

// prefer-* は該当する family を先に試し、無ければ残りを試す。
func TestHostPolicy_PreferTriesTheFamilyFirst(t *testing.T) {
	r := newDirectRig(t, "", mapPolicies{
		"p6.example": {Family: HostFamilyPreferIPv6},
		"p4.example": {Family: HostFamilyPreferIPv4},
	}, "127.0.0.1", "2001:db8::1")
	assert.Equal(t, []string{"[2001:db8::1]:" + r.port}, r.get(t, "p6.example"))
	assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.get(t, "p4.example"))

	only4 := newDirectRig(t, "", mapPolicies{"p6.example": {Family: HostFamilyPreferIPv6}}, "127.0.0.1")
	assert.Equal(t, []string{"127.0.0.1:" + only4.port}, only4.get(t, "p6.example"), "優先する family が無くても失敗にしない")
}

func TestOrderByFamily(t *testing.T) {
	ips := []net.IPAddr{{IP: net.ParseIP("192.0.2.1")}, {IP: net.ParseIP("2001:db8::1")}, {IP: net.ParseIP("192.0.2.2")}, {IP: net.ParseIP("2001:db8::2")}}
	str := func(in []net.IPAddr) []string {
		var out []string
		for _, ip := range in {
			out = append(out, ip.IP.String())
		}
		return out
	}
	assert.Equal(t, []string{"2001:db8::1", "2001:db8::2", "192.0.2.1", "192.0.2.2"}, str(orderByFamily(ips, "ipv6")), "それぞれの中では解決の順")
	assert.Equal(t, []string{"192.0.2.1", "192.0.2.2", "2001:db8::1", "2001:db8::2"}, str(orderByFamily(ips, "ipv4")))
	assert.Equal(t, "192.0.2.1", ips[0].IP.String(), "元の slice は変えない")
}

// ipv4 のホストへは、proxy への CONNECT (#4509) でも IPv4 だけを使う。
func TestHostPolicy_FamilyOfConnectThroughTheProxy(t *testing.T) {
	r := newPinRig(t, pinRigOptions{
		lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("2001:db8::1")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		},
		allowed:  []string{"127.0.0.0/8", "2001:db8::/32"},
		policies: mapPolicies{"example.com": {Family: HostFamilyIPv4}},
		status: func(target string) int {
			if target[0] == '[' {
				return http.StatusBadGateway
			}
			return http.StatusOK
		},
	})
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	assert.Equal(t, "hello example.com:"+r.port, body)
	assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.proxy.connectTargets(), "IPv6 へは CONNECT しない")
}

// direct のホストは、proxy を設定していても proxy を通らない。
func TestHostPolicy_DirectHostSkipsTheProxy(t *testing.T) {
	r := newPinRig(t, pinRigOptions{policies: mapPolicies{"example.com": {Route: HostRouteDirect}}})
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	assert.Equal(t, "hello example.com:"+r.port, body)
	assert.Empty(t, r.proxy.seen(), "proxy へは何も送らない")
}

// direct のホストでも、宛先の検査は直接の接続と同じく行う。
func TestHostPolicy_DirectHostIsStillChecked(t *testing.T) {
	r := newPinRig(t, pinRigOptions{
		allowed:  []string{},
		policies: mapPolicies{"example.com": {Route: HostRouteDirect}},
	})
	_, err := r.get(t, "https://example.com:"+r.port+"/")
	require.ErrorIs(t, err, ErrSSRFBlocked)
	assert.Empty(t, r.proxy.seen())
}

// 中継のある構成での、ホストごとの経路。
func TestHostPolicy_RoutesWithTheRelay(t *testing.T) {
	t.Run("relay moves the relay first whatever the purpose", func(t *testing.T) {
		a := newTestProxy(t, nil)
		w := newFakeRelay(t, "s1")
		r := newRelayRig(t, w, relayRigOptions{
			entries:  []string{a.srv.URL, RelayRouteName},
			purposes: []Purpose{PurposeDeliver, PurposeFetch},
			prefer:   []Purpose{PurposeDeliver},
			policies: mapPolicies{"set.example": {Route: HostRouteRelay}},
		})
		getNote(t, r.client(PurposeFetch), "https://set.example/note")
		assert.Equal(t, int32(1), w.hits.Load(), "preferFor に無い用途でも中継を先に")
		assert.Equal(t, int32(0), a.hits.Load())

		getNote(t, r.client(PurposeFetch), "https://remote.example/note")
		assert.Equal(t, int32(1), w.hits.Load(), "設定の無いホストは preferFor のとおり")
		assert.Equal(t, int32(1), a.hits.Load())
	})
	t.Run("relay keeps to the proxies for requests the relay does not take", func(t *testing.T) {
		a := newTestProxy(t, nil)
		w := newFakeRelay(t, "s1")
		r := newRelayRig(t, w, relayRigOptions{
			entries:  []string{a.srv.URL, RelayRouteName},
			purposes: []Purpose{PurposeDeliver},
			policies: mapPolicies{"set.example": {Route: HostRouteRelay}},
		})
		getNote(t, r.client(PurposeFetch), "https://set.example/note")
		assert.Equal(t, int32(0), w.hits.Load(), "中継の purposes に無い用途")
		assert.Equal(t, int32(1), a.hits.Load())
	})
	t.Run("proxy never uses the relay", func(t *testing.T) {
		a := newTestProxy(t, nil)
		w := newFakeRelay(t, "s1")
		r := newRelayRig(t, w, relayRigOptions{
			entries:  []string{RelayRouteName, a.srv.URL},
			policies: mapPolicies{"set.example": {Route: HostRouteProxy}},
		})
		_, _ = postDelivery(t, r.client(PurposeDeliver), "https://set.example/inbox")
		assert.Equal(t, int32(0), w.hits.Load(), "中継が先頭でも使わない")
		assert.Equal(t, int32(1), a.hits.Load())

		// プロキシが止まっていても、中継へは回さない。
		r.net.setDown(a.addr(), true)
		_, err := postDelivery(t, r.client(PurposeDeliver), "https://set.example/inbox")
		require.Error(t, err)
		assert.Equal(t, int32(0), w.hits.Load())

		_, _ = postDelivery(t, r.client(PurposeDeliver), "https://remote.example/inbox")
		assert.Equal(t, int32(1), w.hits.Load(), "設定の無いホストは一覧のとおり中継へ")
	})
	t.Run("direct uses neither the proxies nor the relay", func(t *testing.T) {
		a := newTestProxy(t, nil)
		w := newFakeRelay(t, "s1")
		dest := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusNoContent) }))
		t.Cleanup(dest.Close)
		_, port, _ := net.SplitHostPort(dest.Listener.Addr().String())
		r := newRelayRig(t, w, relayRigOptions{
			entries:  []string{RelayRouteName, a.srv.URL},
			policies: mapPolicies{"direct.example": {Route: HostRouteDirect}},
		})
		var dialed []string
		r.tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			var d net.Dialer
			return d.DialContext(ctx, network, dest.Listener.Addr().String())
		}
		code, err := doGet(r.client(PurposeDeliver), "http://direct.example:"+port+"/")
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, code)
		assert.Equal(t, int32(0), w.hits.Load())
		assert.Equal(t, int32(0), a.hits.Load())
		assert.Equal(t, []string{"direct.example:" + port}, dialed, "宛先へ直接つなぐ")
	})
	// 中継が受け付ける要求 (https の配送で、中継が先頭) でも、direct なら中継を通らない。
	t.Run("direct skips the relay for requests the relay takes", func(t *testing.T) {
		a := newTestProxy(t, nil)
		w := newFakeRelay(t, "s1")
		dest := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusAccepted) }))
		t.Cleanup(dest.Close)
		r := newRelayRig(t, w, relayRigOptions{
			entries:  []string{RelayRouteName, a.srv.URL},
			prefer:   []Purpose{PurposeDeliver},
			policies: mapPolicies{"example.com": {Route: HostRouteDirect}},
		})
		r.tr.TLSClientConfig = dest.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		r.tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, dest.Listener.Addr().String())
		}
		resp, err := postDelivery(t, r.client(PurposeDeliver), "https://example.com/inbox")
		require.NoError(t, err)
		assert.Equal(t, http.StatusAccepted, resp.StatusCode)
		assert.Equal(t, int32(0), w.hits.Load(), "中継を通らない")
		assert.Equal(t, int32(0), a.hits.Load())
	})
}
