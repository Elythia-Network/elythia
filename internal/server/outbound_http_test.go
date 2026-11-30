package server

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/elythia-network/elythia/plugin"
)

func TestOutboundClient_SharesOneTransportAcrossTimeouts(t *testing.T) {
	s := &Server{config: &config.Config{}}

	ap := s.outboundClient(safehttp.PurposeFetch, 30*time.Second)
	probe := s.outboundClient(safehttp.PurposeFetch, 10*time.Second)
	media := s.outboundClient(safehttp.PurposeMedia, 10*time.Second)

	assert.Same(t, ap.Transport, probe.Transport, "clients of one purpose share one RoundTripper")
	assert.NotSame(t, ap.Transport, media.Transport, "each purpose has its own tag")
	tr := innermostTransport(t, ap.Transport)
	assert.Same(t, s.outboundTransport(), tr, "clients built by outboundClient share one connection pool")
	assert.Same(t, tr, innermostTransport(t, media.Transport))
	assert.Equal(t, 30*time.Second, ap.Timeout)
	assert.Equal(t, 10*time.Second, probe.Timeout)

	assert.Equal(t, 32, tr.MaxIdleConnsPerHost, "the shared transport keeps the per-host idle pool from safehttp")
	assert.Equal(t, 512, tr.MaxIdleConns, "every outbound path shares one idle pool, so its total cap is raised")
	assert.Equal(t, 100, s.newOutboundTransport().MaxIdleConns, "transports built for a single caller keep the safehttp default")
}

func TestIsolatedOutboundClient_DoesNotShareTheTransport(t *testing.T) {
	s := &Server{config: &config.Config{}}

	shared := s.outboundClient(safehttp.PurposeOther, 30*time.Second)
	a := s.isolatedOutboundClient(5 * time.Second)
	b := s.isolatedOutboundClient(5 * time.Second)

	assert.NotSame(t, innermostTransport(t, shared.Transport), innermostTransport(t, a.Transport))
	assert.NotSame(t, innermostTransport(t, a.Transport), innermostTransport(t, b.Transport))
	assert.Equal(t, 5*time.Second, a.Timeout)
}

// 共有した Transport でも、接続を使い回した後でも、allowedPrivateNetworks の外の
// private な宛先は拒否される (#3591)。
func TestOutboundClient_SharedTransportKeepsSSRFGuard(t *testing.T) {
	var newConns int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			atomic.AddInt64(&newConns, 1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)

	s := &Server{config: &config.Config{AllowedPrivateNetworks: []string{"127.0.0.1/32"}}}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })

	get := func(c *http.Client, host string) error {
		resp, err := c.Get("http://" + net.JoinHostPort(host, port) + "/")
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}

	require.NoError(t, get(s.outboundClient(safehttp.PurposeFetch, 30*time.Second), "127.0.0.1"))
	require.NoError(t, get(s.outboundClient(safehttp.PurposeMedia, 10*time.Second), "127.0.0.1"))
	assert.Equal(t, int64(1), atomic.LoadInt64(&newConns), "the second client reuses the first client's connection")

	// 127.0.0.2 は loopback だが allowedPrivateNetworks の外。
	for _, timeout := range []time.Duration{30 * time.Second, 10 * time.Second} {
		err := get(s.outboundClient(safehttp.PurposeFetch, timeout), "127.0.0.2")
		require.Error(t, err)
		assert.ErrorIs(t, err, safehttp.ErrSSRFBlocked)
	}
	assert.Equal(t, int64(1), atomic.LoadInt64(&newConns))
}

func TestDiagnosticOutboundClient_DisablesKeepAlives(t *testing.T) {
	s := &Server{config: &config.Config{}}
	c := s.diagnosticOutboundClient(7 * time.Second)

	tr := innermostTransport(t, c.Transport)
	assert.True(t, tr.DisableKeepAlives)
	assert.NotSame(t, s.outboundTransport(), tr)
	assert.Equal(t, 7*time.Second, c.Timeout)
}

// プラグインに渡す client は共有の Transport を持たない (#3591)。Transport ごと
// プラグインのコードへ出るので、書き換えられると連合の経路にまで効く。
func TestSetupPlugins_PluginHTTPClientDoesNotShareTheOutboundTransport(t *testing.T) {
	s, api := newPluginTestServer(config.RoleServer)
	var got *http.Client
	def := pluginDef("p", func(ctx plugin.Context, _ plugin.Router) error { got = ctx.HTTP(); return nil }, nil)
	require.NoError(t, s.setupPlugins(api, []plugin.Definition{def}, noopStorage))
	require.NotNil(t, got)

	tr := innermostTransport(t, got.Transport)
	assert.NotNil(t, tr.DialContext, "the plugin client is wired with an SSRF-safe transport, not the unwired fallback")
	assert.NotSame(t, s.outboundTransport(), tr)
	assert.Equal(t, pluginHTTPTimeout, got.Timeout)
}

// closedAddr returns a loopback address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

// プロキシが複数あれば、外向きの client はプロキシへの接続で失敗した要求を次の
// プロキシで送り直す (#4291)。共有の client も、プラグインと診断の client も
// 同じ。proxy と proxies の両方があれば proxies を使う。
func TestOutboundClients_FailOverAcrossProxies(t *testing.T) {
	var hits atomic.Int32
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		assert.Equal(t, "93.184.215.14", r.URL.Hostname(), "absolute-form で宛先を受ける")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(live.Close)

	s := &Server{config: &config.Config{
		Proxy:   "http://" + closedAddr(t),
		Proxies: []string{"http://" + closedAddr(t), live.URL},
	}}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })

	clients := map[string]*http.Client{
		"shared":     s.outboundClient(safehttp.PurposeOther, 5*time.Second),
		"isolated":   s.isolatedOutboundClient(5 * time.Second),
		"diagnostic": s.diagnosticOutboundClient(5 * time.Second),
	}
	for name, c := range clients {
		resp, err := c.Get("http://93.184.215.14/")
		require.NoError(t, err, name)
		_ = resp.Body.Close()
	}
	assert.Equal(t, int32(len(clients)), hits.Load())

	a, b := s.outboundClient(safehttp.PurposeFetch, time.Second), s.outboundClient(safehttp.PurposeMedia, 2*time.Second)
	assert.Same(t, innermostTransport(t, a.Transport), innermostTransport(t, b.Transport), "送り直しを重ねても 1 つの接続のプールを共有する")
	assert.Same(t, s.outboundRoundTripper(), unwrapRoundTripper(t, unwrapRoundTripper(t, a.Transport)), "用途の印と数える層の下に送り直しがある")
	_, isTransport := s.outboundRoundTripper().(*http.Transport)
	assert.False(t, isTransport)
}

// プロキシが 1 つ以下なら送り直しを重ねない。`proxy` だけの設定では Transport
// が今と同じ *http.Transport のまま。
func TestWithProxyFailover_OnlyWithSeveralProxies(t *testing.T) {
	tr := &http.Transport{}
	for _, cfg := range []*config.Config{
		{},
		{Proxy: "http://proxy.example:3128"},
		{Proxies: []string{"http://proxy.example:3128"}},
	} {
		s := &Server{config: cfg}
		assert.Same(t, tr, s.withProxyFailover(tr))
	}
	s := &Server{config: &config.Config{Proxies: []string{"http://a.example:3128", "http://b.example:3128"}}}
	assert.NotSame(t, tr, s.withProxyFailover(tr))
}

// unwrapRoundTripper returns what rt wraps, failing when rt wraps nothing.
func unwrapRoundTripper(t *testing.T, rt http.RoundTripper) http.RoundTripper {
	t.Helper()
	u, ok := rt.(interface{ Unwrap() http.RoundTripper })
	require.True(t, ok, "%T wraps nothing", rt)
	return u.Unwrap()
}

// innermostTransport unwraps rt down to the *http.Transport it sends with.
func innermostTransport(t *testing.T, rt http.RoundTripper) *http.Transport {
	t.Helper()
	for {
		if tr, ok := rt.(*http.Transport); ok {
			return tr
		}
		rt = unwrapRoundTripper(t, rt)
	}
}
