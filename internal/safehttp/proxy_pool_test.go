package safehttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeNet は接続を数え、止めた宛先への接続を ECONNREFUSED で失敗させる。
type fakeNet struct {
	mu    sync.Mutex
	down  map[string]bool
	dials map[string]int
}

func newFakeNet() *fakeNet {
	return &fakeNet{down: map[string]bool{}, dials: map[string]int{}}
}

func (f *fakeNet) setDown(addr string, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down[addr] = down
}

func (f *fakeNet) dialCount(addr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials[addr]
}

func (f *fakeNet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	f.mu.Lock()
	f.dials[addr]++
	down := f.down[addr]
	f.mu.Unlock()
	if down {
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// testProxy は forward proxy の役。受けた要求の数と body を覚える。
type testProxy struct {
	srv    *httptest.Server
	hits   atomic.Int32
	mu     sync.Mutex
	bodies []string
}

func newTestProxy(t *testing.T, h http.HandlerFunc) *testProxy {
	t.Helper()
	p := &testProxy{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.bodies = append(p.bodies, string(b))
		p.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *testProxy) addr() string { return p.srv.Listener.Addr().String() }

// syncBuffer は slog の出力を受ける。handler は別 goroutine から書きうる。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func newManualClock() *manualClock { return &manualClock{now: time.Unix(1_700_000_000, 0)} }

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type failoverRig struct {
	tr    *http.Transport
	net   *fakeNet
	clock *manualClock
	logs  *syncBuffer
}

func newFailoverRig(t *testing.T, allowed []string, lookup lookupFunc, proxies ...string) *failoverRig {
	t.Helper()
	r := &failoverRig{net: newFakeNet(), clock: newManualClock(), logs: &syncBuffer{}}
	r.tr = NewSSRFSafeTransport(allowed,
		WithProxies(proxies, nil),
		WithLookup(lookup),
		withClock(r.clock.Now),
		withDial(r.net.dial),
		withLogger(slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelInfo}))),
	)
	t.Cleanup(r.tr.CloseIdleConnections)
	return r
}

func doGet(c *http.Client, u string) (int, error) {
	resp, err := c.Get(u)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// 止まったときは warn、戻ったときは info で 1 行ずつ出す。
const (
	downLog = `level=WARN msg="safehttp: forward proxy is unreachable`
	upLog   = `level=INFO msg="safehttp: forward proxy is reachable again"`
)

var remoteLookup = fakeLookup(map[string][]string{
	"remote.example":   {"93.184.215.14"},
	"internal.example": {"10.0.0.5"},
	// 連合先ごとの設定 (#4510) を持たせる宛先。
	"set.example": {"93.184.215.15"},
})

// 先頭のプロキシが止まっていると、同じ要求を次のプロキシで送る。止まったと
// みなした後の要求は、先頭へつなぎに行かない。warn は 1 行だけ出す。
func TestProxyFailover_SendsThroughNextProxyWhenFirstIsDown(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}

	code, err := doGet(client, "http://remote.example/1")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, int32(1), b.hits.Load())
	assert.Equal(t, 1, r.net.dialCount(a.addr()))

	code, err = doGet(client, "http://remote.example/2")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, int32(2), b.hits.Load())
	assert.Equal(t, 1, r.net.dialCount(a.addr()), "止まったとみなした間は先頭へつなぎに行かない")
	assert.Equal(t, int32(0), a.hits.Load())

	assert.Equal(t, 1, strings.Count(r.logs.String(), downLog))
	assert.Contains(t, r.logs.String(), "using the other proxies until it answers again")
	assert.Contains(t, r.logs.String(), a.addr())
}

// ProxyFailover を通さない Transport でも、止まったプロキシは次の要求から避ける。
// 送り直さないので、その要求自体は失敗する。
func TestNewSSRFSafeTransport_SkipsDownProxyOnNextRequest(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	client := &http.Client{Transport: r.tr, Timeout: 5 * time.Second}

	_, err := doGet(client, "http://remote.example/1")
	require.Error(t, err)
	assert.True(t, isProxyConnectError(errors.Unwrap(err)), "%v", err)
	assert.Equal(t, int32(0), b.hits.Load())

	_, err = doGet(client, "http://remote.example/2")
	require.NoError(t, err)
	assert.Equal(t, int32(1), b.hits.Load())
	assert.Equal(t, 1, r.net.dialCount(a.addr()))
}

// 全部のプロキシが止まっていても、宛先へ直接つながない。直接つなげば通る宛先
// (allowedPrivateNetworks で許した loopback) でも失敗させる。
func TestProxyFailover_NeverConnectsDirectlyWhenEveryProxyIsDown(t *testing.T) {
	var direct atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	tu, err := url.Parse(target.URL)
	require.NoError(t, err)

	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	lookup := fakeLookup(map[string][]string{"target.example": {"127.0.0.1"}})
	r := newFailoverRig(t, []string{"127.0.0.0/8"}, lookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	r.net.setDown(b.addr(), true)

	u := "http://target.example:" + tu.Port() + "/"
	for _, rt := range []http.RoundTripper{ProxyFailover(r.tr), r.tr} {
		client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
		for i := 0; i < 3; i++ {
			_, err := doGet(client, u)
			require.Error(t, err)
			r.clock.Advance(10 * time.Second)
		}
	}
	assert.Equal(t, int32(0), direct.Load(), "直接つないではいけない")
	assert.Equal(t, 0, r.net.dialCount(tu.Host))
	assert.Equal(t, 0, r.net.dialCount(net.JoinHostPort("127.0.0.1", tu.Port())))
	assert.Positive(t, r.net.dialCount(a.addr()))
	assert.Positive(t, r.net.dialCount(b.addr()))

	// 止まっているときも Transport.Proxy は nil (= 直接) を返さない。
	req := httptest.NewRequest(http.MethodGet, u, nil)
	got, err := r.tr.Proxy(req)
	require.NoError(t, err)
	require.NotNil(t, got)

	// 1 つの要求で全部試し終えたら、エラーにする (nil を返さない)。
	att := newProxyAttempt()
	att.exclude(0, 2)
	att.exclude(1, 2)
	got, err = r.tr.Proxy(req.WithContext(context.WithValue(req.Context(), proxyAttemptKey{}, att)))
	assert.Nil(t, got)
	assert.ErrorIs(t, err, errNoProxyLeft)
}

// 止まったプロキシは 30 秒は避け、過ぎたら試し直す。戻っていればまた先頭を
// 使い、info を 1 行出す。戻っていなければ次を使い、warn は出し直さない。
func TestProxyFailover_ReturnsToRecoveredProxy(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}
	get := func() {
		t.Helper()
		_, err := doGet(client, "http://remote.example/")
		require.NoError(t, err)
	}

	get()
	assert.Equal(t, int32(1), b.hits.Load())

	r.clock.Advance(proxyRetryAfter - time.Second)
	get()
	assert.Equal(t, int32(2), b.hits.Load())
	assert.Equal(t, 1, r.net.dialCount(a.addr()), "30 秒たつまでは試し直さない")

	// 30 秒たっても止まったまま: 試して失敗し、次で送る。warn は出し直さない。
	r.clock.Advance(time.Second)
	get()
	assert.Equal(t, 2, r.net.dialCount(a.addr()))
	assert.Equal(t, int32(3), b.hits.Load())
	assert.Equal(t, 1, strings.Count(r.logs.String(), downLog))

	r.net.setDown(a.addr(), false)
	r.clock.Advance(proxyRetryAfter)
	get()
	assert.Equal(t, int32(1), a.hits.Load(), "戻ったプロキシをまた使う")
	get()
	assert.Equal(t, int32(2), a.hits.Load())
	assert.Equal(t, int32(3), b.hits.Load())
	assert.Equal(t, 1, strings.Count(r.logs.String(), upLog))
	assert.Equal(t, 1, strings.Count(r.logs.String(), downLog))
}

// プロキシへつながった後の失敗では、別のプロキシで送り直さない。要求は宛先に
// 届いているかもしれない。プロキシは止まったとみなさない。
func TestProxyFailover_DoesNotResendAfterReachingTheProxy(t *testing.T) {
	cases := map[string]struct {
		handler http.HandlerFunc
		url     string
		code    int
	}{
		"error response": {
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
			url:     "http://remote.example/",
			code:    http.StatusBadGateway,
		},
		"connection closed before the response": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			},
			url: "http://remote.example/",
		},
		"CONNECT refused": {
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
			url:     "https://remote.example/",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a, b := newTestProxy(t, tc.handler), newTestProxy(t, nil)
			r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
			client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}

			for i := 1; i <= 2; i++ {
				code, err := doGet(client, tc.url)
				if tc.code != 0 {
					require.NoError(t, err)
					assert.Equal(t, tc.code, code)
				} else {
					require.Error(t, err)
				}
				assert.Equal(t, int32(i), a.hits.Load(), "止まったとみなさず、次の要求も先頭へ")
			}
			assert.Equal(t, int32(0), b.hits.Load(), "送り直さない")
			assert.NotContains(t, r.logs.String(), "unreachable")
		})
	}
}

// body のある要求は、GetBody で巻き戻せるときだけ送り直す。
func TestProxyFailover_ResendsBodyOnlyWhenRewindable(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	rt := ProxyFailover(r.tr)

	r.net.setDown(a.addr(), true)
	req, err := http.NewRequest(http.MethodPost, "http://remote.example/inbox", strings.NewReader("payload"))
	require.NoError(t, err)
	require.NotNil(t, req.GetBody)
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	b.mu.Lock()
	assert.Equal(t, []string{"payload"}, b.bodies)
	b.mu.Unlock()

	// 30 秒たって先頭を試し直す要求の body が巻き戻せないなら、送り直さない。
	r.clock.Advance(proxyRetryAfter)
	req, err = http.NewRequest(http.MethodPost, "http://remote.example/inbox", io.NopCloser(strings.NewReader("once")))
	require.NoError(t, err)
	req.GetBody = nil
	_, err = rt.RoundTrip(req)
	require.Error(t, err)
	assert.True(t, isProxyConnectError(err), "%v", err)
	assert.Equal(t, int32(1), b.hits.Load())

	// GetBody が失敗したときも送り直さない。
	r.clock.Advance(proxyRetryAfter)
	req, err = http.NewRequest(http.MethodPost, "http://remote.example/inbox", strings.NewReader("x"))
	require.NoError(t, err)
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("cannot rewind") }
	_, err = rt.RoundTrip(req)
	require.Error(t, err)
	assert.True(t, isProxyConnectError(err), "%v", err)
	assert.Equal(t, int32(1), b.hits.Load())
}

// https のプロキシとの TLS の握手の失敗は、要求が出る前の失敗なので次で送る。
// ただし止まったとはみなさない (判断は TCP の接続の成否だけ)。warn は出ず、次の
// 要求も先頭を試し、握手の失敗を待ってから次へ送り直す。握手が通るようになれば
// そのまま先頭を使う。
func TestProxyFailover_HTTPSProxyTLSFailureResendsWithoutMarkingDown(t *testing.T) {
	var aHits atomic.Int32
	tlsProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(tlsProxy.Close)
	b := newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, tlsProxy.URL, b.srv.URL)
	// 最初はプロキシの証明書を信頼しない (握手が失敗する)。
	r.tr.TLSClientConfig = &tls.Config{RootCAs: x509.NewCertPool()}
	client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}
	aAddr := tlsProxy.Listener.Addr().String()
	get := func() {
		t.Helper()
		_, err := doGet(client, "http://remote.example/")
		require.NoError(t, err)
	}

	for i := 1; i <= 2; i++ {
		get()
		assert.Equal(t, int32(i), b.hits.Load(), "握手の失敗は次で送る")
		assert.Equal(t, i, r.net.dialCount(aAddr), "止まったとみなさないので、次の要求も先頭を試す")
	}
	assert.NotContains(t, r.logs.String(), "forward proxy is")

	r.tr.TLSClientConfig.RootCAs = tlsProxy.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	get()
	assert.Equal(t, int32(1), aHits.Load())
	assert.Equal(t, int32(2), b.hits.Load())
	assert.NotContains(t, r.logs.String(), "forward proxy is")
}

// 止まったとみなすより前に始めた TCP の接続が後から通っても、戻さない。止まった
// とみなした後に始めた接続が通れば戻す (実際の接続の経路で確かめる)。
func TestNewSSRFSafeTransport_DialStartedBeforeDownDoesNotBringBack(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	// A への接続の 1 本目は、止まったと記録されるまで待たせてから通す。
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	base := r.net.dial
	tr2 := NewSSRFSafeTransport(nil, WithProxies([]string{a.srv.URL, b.srv.URL}, nil), WithLookup(remoteLookup),
		withClock(r.clock.Now), withLogger(slog.New(slog.NewTextHandler(r.logs, nil))),
		withDial(func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == a.addr() {
				first := false
				once.Do(func() { first = true })
				if first {
					close(started)
					<-release
				}
			}
			return base(ctx, network, addr)
		}))
	t.Cleanup(tr2.CloseIdleConnections)
	slow := make(chan error, 1)
	go func() {
		_, err := doGet(&http.Client{Transport: tr2, Timeout: 5 * time.Second}, "http://remote.example/slow")
		slow <- err
	}()
	<-started
	// 遅い接続の途中で、別の接続が失敗して止まったとみなされる。
	r.clock.Advance(time.Second)
	r.net.setDown(a.addr(), true)
	_, err := doGet(&http.Client{Transport: ProxyFailover(tr2), Timeout: 5 * time.Second}, "http://remote.example/fail")
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(r.logs.String(), downLog))
	// 遅い接続 (止まったとみなす前に始めたもの) が通る。
	r.net.setDown(a.addr(), false)
	close(release)
	require.NoError(t, <-slow)
	assert.Equal(t, 0, strings.Count(r.logs.String(), upLog), "前に始めた接続の成功では戻さない")
	_, err = doGet(&http.Client{Transport: ProxyFailover(tr2), Timeout: 5 * time.Second}, "http://remote.example/next")
	require.NoError(t, err)
	assert.Equal(t, int32(2), b.hits.Load(), "まだ止まったとみなしている")

	// 期限が来て試し直す接続 (止まったとみなした後に始めたもの) が通れば戻す。
	r.clock.Advance(proxyRetryAfter)
	tr2.CloseIdleConnections()
	_, err = doGet(&http.Client{Transport: ProxyFailover(tr2), Timeout: 5 * time.Second}, "http://remote.example/back")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(r.logs.String(), upLog))
}

// 送り直しの先は、使えるかの判断と同じロックの中で予約する。期限が来た止まった
// ものを予約すると期限を延ばすので、別の要求の pick はそれを試し直さない。期限前の
// 止まったものは予約しない。
func TestProxyPool_ReserveClaimsOnlyUsableProxies(t *testing.T) {
	clock := newManualClock()
	p := newProxyPool([]string{"http://a.example:1", "http://b.example:2"}, clock.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.markDown("a.example:1", errors.New("x"))
	p.markDown("b.example:2", errors.New("x"))
	att := newProxyAttempt()
	att.exclude(0, 2)
	assert.False(t, p.reserve(att), "期限前の止まったものへは送り直さない")
	_, ok := att.pinned()
	assert.False(t, ok)

	clock.Advance(proxyRetryAfter)
	require.True(t, p.reserve(att))
	i, ok := att.pinned()
	require.True(t, ok)
	assert.Equal(t, 1, i)
	other := newProxyAttempt()
	other.exclude(0, 2)
	assert.False(t, p.reserve(other), "予約で期限を延ばしたので、別の要求は試し直さない")

	// 予約したものを Transport.Proxy が使う。
	req := httptest.NewRequest(http.MethodGet, "http://remote.example/", nil)
	u, err := p.proxyFor(req.WithContext(context.WithValue(req.Context(), proxyAttemptKey{}, att)))
	require.NoError(t, err)
	assert.Equal(t, "b.example:2", u.Host)
}

// 予約したもの (期限を延ばした) を、Transport.Proxy が選び直さずに使う。選び直すと、
// 期限前の止まったもののうち一番早く戻る予定の別のものへ流れる。
func TestProxyPool_ProxyForUsesTheReservation(t *testing.T) {
	clock := newManualClock()
	p := newProxyPool([]string{"http://a.example:1", "http://b.example:2", "http://c.example:3"}, clock.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.markDown("b.example:2", errors.New("x"))
	clock.Advance(proxyRetryAfter - time.Second)
	p.markDown("c.example:3", errors.New("x"))
	clock.Advance(time.Second) // B は期限が来た、C は期限前
	att := newProxyAttempt()
	att.exclude(0, 3)
	require.True(t, p.reserve(att))
	req := httptest.NewRequest(http.MethodGet, "http://remote.example/", nil)
	u, err := p.proxyFor(req.WithContext(context.WithValue(req.Context(), proxyAttemptKey{}, att)))
	require.NoError(t, err)
	assert.Equal(t, "b.example:2", u.Host)
}

// net/http は 1 回の RoundTrip の中でも、使い回した接続が閉じていたときに
// Transport.Proxy を呼び直して送り直す。その送り直しで、プロキシを「試した」と
// して除かない。プロキシが 1 つでも失敗せず、2 つでも健全な先頭のまま送る。
func TestProxyFailover_KeepsTheProxyForNetHTTPInternalRetry(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d proxies", n), func(t *testing.T) {
			var mu sync.Mutex
			perConn := map[string]int{}
			var served atomic.Int32
			// 同じ接続の 2 本目の要求は、読んだ後に何も返さずに閉じる (相手が idle の
			// 接続を閉じたのと同じ)。net/http は新しい接続で送り直す。
			a := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				perConn[r.RemoteAddr]++
				k := perConn[r.RemoteAddr]
				mu.Unlock()
				if k == 2 {
					if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
						_ = conn.Close()
					}
					return
				}
				served.Add(1)
				w.WriteHeader(http.StatusOK)
			})
			proxies := []string{a.srv.URL}
			var b *testProxy
			if n == 2 {
				b = newTestProxy(t, nil)
				proxies = append(proxies, b.srv.URL)
			}
			r := newFailoverRig(t, nil, remoteLookup, proxies...)
			client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}

			for i := 0; i < 2; i++ {
				_, err := doGet(client, "http://remote.example/")
				require.NoError(t, err, "request %d", i)
			}
			assert.Equal(t, int32(2), served.Load())
			assert.Equal(t, 2, r.net.dialCount(a.addr()), "2 本目は使い回した接続が閉じていて、新しく張り直した")
			if b != nil {
				assert.Equal(t, int32(0), b.hits.Load(), "健全な先頭の中の送り直しを別のプロキシへ流さない")
			}
		})
	}
}

// 全部止まっていて期限前なら、1 回 (一番早く試し直す予定のもの) だけ試して
// 失敗させる。全部のプロキシへ順に接続しに行かない。
func TestProxyFailover_TriesOnceWhenEveryProxyIsDownBeforeRetry(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	r.net.setDown(b.addr(), true)
	client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}

	// 1 本目はどちらも止まったと知らないので、両方を試す。
	_, err := doGet(client, "http://remote.example/")
	require.Error(t, err)
	assert.Equal(t, 1, r.net.dialCount(a.addr()))
	assert.Equal(t, 1, r.net.dialCount(b.addr()))

	// 2 本目は、一番早く試し直す予定の A だけを試す。
	r.clock.Advance(time.Second)
	_, err = doGet(client, "http://remote.example/")
	require.Error(t, err)
	assert.True(t, isProxyConnectError(err), "%v", err)
	assert.Equal(t, 2, r.net.dialCount(a.addr()))
	assert.Equal(t, 1, r.net.dialCount(b.addr()), "期限前の B へは送り直さない")
}

// どのプロキシを選ぶ場面でも、内部の IP へ向かう要求は断る。どのプロキシにも
// 届かず、送り直しもしない。
func TestProxyFailover_RejectsPrivateDestinationsWhicheverProxyIsChosen(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	client := &http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}
	private := []string{"http://10.0.0.5/", "http://internal.example/", "http://169.254.169.254/", "http://127.1/"}

	// 先頭が使える場面。
	for _, u := range private {
		_, err := doGet(client, u)
		assert.ErrorIs(t, err, ErrSSRFBlocked, u)
	}
	// 先頭が止まり、2 つ目を選ぶ場面。
	r.net.setDown(a.addr(), true)
	_, err := doGet(client, "http://remote.example/")
	require.NoError(t, err)
	require.Equal(t, int32(1), b.hits.Load())
	for _, u := range private {
		_, err := doGet(client, u)
		assert.ErrorIs(t, err, ErrSSRFBlocked, u)
	}
	// 全部止まっている場面。
	r.net.setDown(b.addr(), true)
	r.tr.CloseIdleConnections() // 張ってある B への接続を使わせない
	r.clock.Advance(proxyRetryAfter)
	_, err = doGet(client, "http://remote.example/")
	require.Error(t, err)
	for _, u := range private {
		_, err := doGet(client, u)
		assert.ErrorIs(t, err, ErrSSRFBlocked, u)
	}

	assert.Equal(t, int32(0), a.hits.Load())
	assert.Equal(t, int32(1), b.hits.Load())
}

// `proxy` だけの設定 (プロキシが 1 つ) は以前と同じ: 止まっていても毎回その
// プロキシへつなぎに行き、直接はつながない。ProxyFailover を重ねても同じ。
func TestNewSSRFSafeTransport_SingleProxyKeepsUsingItWhenDown(t *testing.T) {
	a := newTestProxy(t, nil)
	fn := newFakeNet()
	logs := &syncBuffer{}
	tr := NewSSRFSafeTransport(nil, WithProxy(a.srv.URL, nil), WithLookup(remoteLookup), withDial(fn.dial),
		withLogger(slog.New(slog.NewTextHandler(logs, nil))))
	t.Cleanup(tr.CloseIdleConnections)
	fn.setDown(a.addr(), true)

	for i, rt := range []http.RoundTripper{tr, ProxyFailover(tr)} {
		client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
		_, err := doGet(client, "http://remote.example/")
		require.Error(t, err)
		assert.Equal(t, i+1, fn.dialCount(a.addr()), "止まっていても同じプロキシを試す")
	}
	fn.setDown(a.addr(), false)
	_, err := doGet(&http.Client{Transport: tr, Timeout: 5 * time.Second}, "http://remote.example/")
	require.NoError(t, err)
	assert.Equal(t, int32(1), a.hits.Load())

	// 1 つだけでも、止まったときと戻ったときにログを出す。避ける先が無いので、
	// 「他を使う」とは書かない。
	assert.Equal(t, 1, strings.Count(logs.String(), downLog))
	assert.Contains(t, logs.String(), "outbound requests fail until it answers again")
	assert.NotContains(t, logs.String(), "using the other proxies")
	assert.Equal(t, 1, strings.Count(logs.String(), upLog))
}

// 巻き戻せない body の要求は、送り直さないので、試し直しの番 (期限の延長) を
// 使わない。使うと、期限の来たプロキシを次の要求が試せなくなる。
func TestProxyFailover_UnrewindableBodyDoesNotUseTheRetrySlot(t *testing.T) {
	for name, getBody := range map[string]func() (io.ReadCloser, error){
		"no GetBody":    nil,
		"GetBody fails": func() (io.ReadCloser, error) { return nil, errors.New("cannot rewind") },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := newTestProxy(t, nil), newTestProxy(t, nil)
			r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
			rt := ProxyFailover(r.tr)
			client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
			r.net.setDown(a.addr(), true)
			r.net.setDown(b.addr(), true)
			_, err := doGet(client, "http://remote.example/")
			require.Error(t, err)

			r.clock.Advance(proxyRetryAfter)
			r.net.setDown(b.addr(), false)
			req, err := http.NewRequest(http.MethodPost, "http://remote.example/inbox", io.NopCloser(strings.NewReader("once")))
			require.NoError(t, err)
			req.GetBody = getBody
			_, err = rt.RoundTrip(req)
			require.Error(t, err)
			assert.Equal(t, int32(0), b.hits.Load())

			_, err = doGet(client, "http://remote.example/")
			require.NoError(t, err, "期限の来た B を次の要求が試せる")
			assert.Equal(t, int32(1), b.hits.Load())
		})
	}
}

// 巻き戻した body は、送り直さないと決まったら閉じる。
func TestProxyFailover_ClosesRewoundBodyWhenNotResending(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	rt := ProxyFailover(r.tr)
	r.net.setDown(a.addr(), true)
	r.net.setDown(b.addr(), true)
	_, err := doGet(&http.Client{Transport: rt, Timeout: 5 * time.Second}, "http://remote.example/")
	require.Error(t, err)

	var closed atomic.Int32
	req, err := http.NewRequest(http.MethodPost, "http://remote.example/inbox", strings.NewReader("x"))
	require.NoError(t, err)
	req.GetBody = func() (io.ReadCloser, error) {
		return closeCounter{Reader: strings.NewReader("x"), n: &closed}, nil
	}
	_, err = rt.RoundTrip(req)
	require.Error(t, err)
	assert.Equal(t, int32(1), closed.Load())
}

type closeCounter struct {
	io.Reader
	n *atomic.Int32
}

func (c closeCounter) Close() error { c.n.Add(1); return nil }

// プロキシの無い Transport に重ねても、そのまま通す。
func TestProxyFailover_PassesThroughWithoutProxies(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(target.Close)
	tr := NewSSRFSafeTransport([]string{"127.0.0.0/8"})
	t.Cleanup(tr.CloseIdleConnections)
	code, err := doGet(&http.Client{Transport: ProxyFailover(tr)}, target.URL)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTeapot, code)
	assertNoProxy(t, tr, "プロキシを使わない")
}

// 要求の取り消しで止まった接続は、プロキシの故障に数えない。
func TestProxyPool_DialCanceledIsNotDown(t *testing.T) {
	p := newProxyPool([]string{"http://proxy.example:3128"}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.dial(ctx, func(ctx context.Context, _, _ string) (net.Conn, error) { return nil, ctx.Err() }, "tcp", "proxy.example:3128")
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, p.health)

	_, err = p.dial(context.Background(), func(context.Context, string, string) (net.Conn, error) {
		return nil, syscall.ECONNREFUSED
	}, "tcp", "proxy.example:3128")
	require.Error(t, err)
	assert.True(t, p.health["proxy.example:3128"].down)
}

func TestNewProxyPool(t *testing.T) {
	assert.Nil(t, newProxyPool(nil, nil, nil))
	assert.Nil(t, newProxyPool([]string{"", "://bad", "http://"}, nil, nil))

	p := newProxyPool([]string{"", "http://a.example", "https://b.example", "socks5://[::1]", "http://c.example:3128", "://bad"}, nil, nil)
	require.NotNil(t, p)
	var addrs []string
	for _, ep := range p.endpoints {
		addrs = append(addrs, ep.addr)
	}
	assert.Equal(t, []string{"a.example:80", "b.example:443", "[::1]:1080", "c.example:3128"}, addrs)
	_, ok := p.endpointByAddr("b.example:443")
	assert.True(t, ok)
	_, ok = p.endpointByAddr("b.example:80")
	assert.False(t, ok)
	assert.NotNil(t, p.now)
	assert.NotNil(t, p.logger)
}

// 全部止まっているときは、一番早く試し直す予定のものを選ぶ。
func TestProxyPool_PicksTheSoonestWhenAllAreDown(t *testing.T) {
	clock := newManualClock()
	p := newProxyPool([]string{"http://a.example:1", "http://b.example:2"}, clock.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.markDown("b.example:2", errors.New("x"))
	clock.Advance(time.Second)
	p.markDown("a.example:1", errors.New("x"))
	assert.Equal(t, 1, p.pick(nil))
	assert.Equal(t, 1, p.pick(nil), "全部止まっているときは期限を延ばさない")
	assert.False(t, p.reserve(newProxyAttempt()), "期限前なら送り直さない")

	att := newProxyAttempt()
	att.exclude(1, 2)
	assert.Equal(t, 0, p.pick(att))
	att.exclude(0, 2)
	assert.Equal(t, -1, p.pick(att))

	p.markUp("a.example:1", clock.Now())
	p.markUp("never-seen.example:1", clock.Now())
	assert.Equal(t, 0, p.pick(nil))
}

// 30 秒たって試し直すのは 1 本の要求だけ。結果が分かるまでの間の要求は次の
// プロキシへ行く。
func TestProxyPool_RetriesWithOneRequestAtATime(t *testing.T) {
	clock := newManualClock()
	p := newProxyPool([]string{"http://a.example:1", "http://b.example:2"}, clock.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.markDown("a.example:1", errors.New("x"))
	assert.Equal(t, 1, p.pick(nil))
	clock.Advance(proxyRetryAfter)
	assert.Equal(t, 0, p.pick(nil), "試し直す")
	assert.Equal(t, 1, p.pick(nil), "試している間は次へ")
	p.markUp("a.example:1", clock.Now())
	assert.Equal(t, 0, p.pick(nil))
}

// 止まったとみなすより前に始めた TCP の接続が後から通っても戻さない。後に始めた
// 接続が通れば戻す。
func TestProxyPool_IgnoresSuccessOfDialStartedBeforeDown(t *testing.T) {
	clock := newManualClock()
	logs := &syncBuffer{}
	p := newProxyPool([]string{"http://a.example:1"}, clock.Now, slog.New(slog.NewTextHandler(logs, nil)))
	before := clock.Now()
	clock.Advance(time.Second)
	p.markDown("a.example:1", errors.New("x"))
	p.markUp("a.example:1", before)
	assert.True(t, p.health["a.example:1"].down)
	assert.NotContains(t, logs.String(), "reachable again")
	p.markUp("a.example:1", clock.Now())
	assert.False(t, p.health["a.example:1"].down)
	assert.Contains(t, logs.String(), "reachable again")
}

// net/http が dial する形 (canonicalAddr) と同じ形でプロキシを見分ける。大文字の
// host のプロキシでも、宛先の SSRF の検査に回さずにつなぐ。
func TestProxyDialAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"http://Proxy.Example":     "Proxy.Example:80",
		"https://proxy.example":    "proxy.example:443",
		"socks5://proxy.example":   "proxy.example:1080",
		"socks5h://proxy.example":  "proxy.example:1080",
		"http://プロキシ.example:3128": "xn--nckua8gwd.example:3128",
		"http://[::1]:3128":        "[::1]:3128",
	} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, want, proxyDialAddr(u), raw)
	}

	live := newTestProxy(t, nil)
	_, port, err := net.SplitHostPort(live.addr())
	require.NoError(t, err)
	r := newFailoverRig(t, nil, remoteLookup, "http://LocalHost:"+port)
	_, err = doGet(&http.Client{Transport: ProxyFailover(r.tr), Timeout: 5 * time.Second}, "http://remote.example/")
	require.NoError(t, err)
	assert.Equal(t, int32(1), live.hits.Load())
	assert.Equal(t, 1, r.net.dialCount("LocalHost:"+port), "net/http は大文字のまま dial する")
}

// 同じアドレスを別の scheme で書いたら、最初のものだけを使う (1 つの port で
// http と socks5 を話す proxy で、接続の開き方を取り違えないように)。
func TestNewProxyPool_KeepsTheFirstOfTheSameAddress(t *testing.T) {
	var logs strings.Builder
	p := newProxyPool([]string{"http://p.example:7890", "socks5://p.example:7890", "https://q.example"}, nil,
		slog.New(slog.NewTextHandler(&logs, nil)))
	require.NotNil(t, p)
	require.Len(t, p.endpoints, 2)
	assert.Equal(t, "http", p.endpoints[0].url.Scheme)
	assert.Equal(t, "q.example:443", p.endpoints[1].addr)
	assert.Contains(t, logs.String(), "same address")
}

func TestProxyAttempt(t *testing.T) {
	var nilAtt *proxyAttempt
	assert.False(t, nilAtt.excluded(0))
	nilAtt.chose(nil, 0)
	_, ok := nilAtt.pinned()
	assert.False(t, ok)

	a := newProxyAttempt()
	_, ok = a.pinned()
	assert.False(t, ok)
	a.pin(1)
	i, ok := a.pinned()
	assert.True(t, ok)
	assert.Equal(t, 1, i)
	pool, i := a.chosen()
	assert.Nil(t, pool)
	assert.Equal(t, -1, i, "プロキシを選んでいない要求は送り直さない")
	a.exclude(0, 2)
	assert.True(t, a.excluded(0))
	assert.False(t, a.excluded(1))
	assert.False(t, a.excluded(5))
}

func TestIsProxyConnectError(t *testing.T) {
	assert.True(t, isProxyConnectError(&url.Error{Op: "Get", Err: &net.OpError{Op: "proxyconnect", Err: syscall.ECONNREFUSED}}))
	assert.False(t, isProxyConnectError(&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}))
	assert.False(t, isProxyConnectError(io.EOF))
	assert.False(t, isProxyConnectError(nil))
}

// 取り消した要求は送り直さない。
func TestProxyFailover_StopsWhenRequestIsCanceled(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	rt := ProxyFailover(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		resp, err := r.tr.RoundTrip(req)
		cancel()
		return resp, err
	}))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://remote.example/", nil)
	require.NoError(t, err)
	_, err = rt.RoundTrip(req)
	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load(), "取り消した後に送り直さない")
	assert.Equal(t, int32(0), b.hits.Load())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
