package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/elythia-network/elythia/internal/testutil"
)

// 設定の workers と safehttp の名前は同じでなければならない。
func TestRelayRouteNameMatchesSafehttp(t *testing.T) {
	assert.Equal(t, safehttp.RelayRouteName, config.RelayRouteName)
}

// 当日の件数は Redis で、キーの接頭辞の下に日ごとに数え、期限を付ける。
func TestRedisRelayCounter(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	c := &redisRelayCounter{rdb: rdb, prefix: "mk:"}
	ctx := context.Background()

	for want := int64(1); want <= 2; want++ {
		n, err := c.Incr(ctx, "2026-11-30")
		require.NoError(t, err)
		assert.Equal(t, want, n)
	}
	n, err := c.Incr(ctx, "2026-12-01")
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "日ごとに数える")
	assert.Equal(t, redisRelayCountTTL, mr.TTL("mk:workersRelay:count:2026-11-30"))

	// 閉じるとポートを手放し、並行する別のテストの miniredis が拾うとつながってしまう
	// (#4446)。ポートを持ったまま、接続を切る。
	testutil.MiniredisDown(mr)
	_, err = c.Incr(ctx, "2026-11-30")
	require.Error(t, err)
}

// proxies に workers があれば、配送の client はプロキシが止まっているときに
// 中継 Worker で送り、当日の件数を Redis で数える。取得の client は中継を
// 使わない (purposes の既定は deliver だけ)。
func TestOutboundClients_DeliverThroughTheRelayWhenTheProxyIsDown(t *testing.T) {
	var hits atomic.Int32
	var gotURL atomic.Value
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get(safehttp.RelayHeaderAuth) != "secret" {
			w.Header().Set(safehttp.RelayHeaderError, "auth")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotURL.Store(r.Header.Get(safehttp.RelayHeaderURL))
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set(safehttp.RelayHeaderOK, "ok")
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(worker.Close)
	// 止まったプロキシ: つないでも断られる。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	deadProxy := "http://" + ln.Addr().String()
	require.NoError(t, ln.Close())

	// 止まったプロキシの warn を数える。経路の並びを Transport のあいだで共有して
	// いれば、止まったとみなすのは 1 回だけ。slog の default はプロセス共有
	// なので戻す。
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var logs bytes.Buffer
	var logsMu sync.Mutex
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		logsMu.Lock()
		defer logsMu.Unlock()
		return logs.Write(p)
	}), nil)))

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	s := &Server{
		config: &config.Config{
			AllowedPrivateNetworks: []string{"127.0.0.1/32"},
			Proxies:                []string{deadProxy, config.RelayRouteName},
			Redis:                  config.RedisOptions{Prefix: "mk"},
			WorkersRelay: config.WorkersRelayOptions{
				Endpoint:   worker.URL,
				Secrets:    []string{"secret"},
				Purposes:   []string{"deliver"},
				DailyLimit: 10,
			},
		},
		redis: &cache.RedisClients{Default: rdb},
		outboundLookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IPAddr{{IP: ip}}, nil
			}
			if host == "remote.example" {
				return []net.IPAddr{{IP: net.ParseIP("93.184.215.14")}}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
	}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })
	require.NotNil(t, s.outboundRoutes())

	resp, err := s.outboundClient(safehttp.PurposeDeliver, 5*time.Second).Post("https://remote.example/inbox", "application/activity+json", strings.NewReader(`{}`))
	require.NoError(t, err)
	drain(t, resp, nil)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, "https://remote.example/inbox", gotURL.Load())
	day := time.Now().UTC().Format(time.DateOnly)
	got, err := mr.Get("mk:workersRelay:count:" + day)
	require.NoError(t, err)
	assert.Equal(t, "1", got)

	_, err = s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get("https://remote.example/note")
	require.Error(t, err, "取得は止まったプロキシしか使えない")
	assert.Equal(t, int32(1), hits.Load())

	// プラグインと疎通の診断の client も、同じ経路の一覧を使う。
	for _, c := range []*http.Client{s.isolatedOutboundClient(5 * time.Second), s.diagnosticOutboundClient(5 * time.Second)} {
		req, err := http.NewRequestWithContext(safehttp.WithPurpose(context.Background(), safehttp.PurposeDeliver),
			http.MethodPost, "https://remote.example/inbox", strings.NewReader(`{}`))
		require.NoError(t, err)
		resp, err := c.Do(req)
		drain(t, resp, err)
	}
	assert.Equal(t, int32(3), hits.Load())
	logsMu.Lock()
	defer logsMu.Unlock()
	assert.Equal(t, 1, strings.Count(logs.String(), "forward proxy is unreachable"), "止まったプロキシの記録を Transport のあいだで共有する")
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// proxies に workers が無ければ、中継の無い経路の一覧を作る (#4358。止まった
// プロキシの記録を全部の Transport で共有し、管理画面に出すため)。中継は作らない。
func TestOutboundRoutes_WithoutTheRelay(t *testing.T) {
	s := &Server{config: &config.Config{Proxies: []string{"http://a.example:3128"}}}
	require.NotNil(t, s.outboundRoutes())
	assert.False(t, s.outboundRoutes().HasRelay())
	assert.Nil(t, s.outboundRelay())
}

// 作れない設定では、中継を使わずプロキシだけで送る。
func TestOutboundRoutes_FallsBackToProxiesOnBadConfig(t *testing.T) {
	s := &Server{config: &config.Config{
		Proxies:      []string{"http://a.example:3128", config.RelayRouteName},
		WorkersRelay: config.WorkersRelayOptions{Endpoint: "https://relay.example"},
	}}
	assert.NotNil(t, s.outboundRoutes())
	assert.Nil(t, s.outboundRelay(), "シークレットが無い")

	s = &Server{config: &config.Config{Proxies: []string{config.RelayRouteName}}}
	assert.Nil(t, s.outboundRoutes(), "プロキシの無い並び")
	assert.Nil(t, s.outboundRelay())
}

// preferFor に挙げた用途 (配送) はプロキシが動いていても中継を先に使い、挙げて
// いない用途 (取得) は proxies の並びのとおりプロキシを先に使う (#4413)。
func TestOutboundClients_PreferForPerPurpose(t *testing.T) {
	var workerHits atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workerHits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set(safehttp.RelayHeaderOK, "ok")
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(worker.Close)
	// 動いているプロキシ: CONNECT を受けたことだけ数えて断る。
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)

	s := &Server{
		config: &config.Config{
			AllowedPrivateNetworks: []string{"127.0.0.1/32"},
			Proxies:                []string{proxy.URL, config.RelayRouteName},
			WorkersRelay: config.WorkersRelayOptions{
				Endpoint:   worker.URL,
				Secrets:    []string{"secret"},
				Purposes:   []string{"deliver", "fetch"},
				PreferFor:  []string{"deliver"},
				DailyLimit: 10,
			},
		},
		outboundLookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IPAddr{{IP: ip}}, nil
			}
			if host == "remote.example" {
				return []net.IPAddr{{IP: net.ParseIP("93.184.215.14")}}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
	}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })

	resp, err := s.outboundClient(safehttp.PurposeDeliver, 5*time.Second).Post("https://remote.example/inbox", "application/activity+json", strings.NewReader(`{}`))
	require.NoError(t, err)
	drain(t, resp, nil)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, int32(1), workerHits.Load(), "配送は中継を先に使う")
	assert.Equal(t, int32(0), proxyHits.Load())

	resp, err = s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get("https://remote.example/note")
	if err == nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err, "プロキシが CONNECT を断る")
	assert.Equal(t, int32(1), proxyHits.Load(), "取得はプロキシを先に使う")
	assert.Equal(t, int32(1), workerHits.Load())
}
