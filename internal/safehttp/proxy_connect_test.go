package safehttp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingProxy is a forward proxy that records each request it gets and
// answers CONNECT with status(target): 200 opens a tunnel to the real target
// (any CONNECT target is sent to realTarget), anything else is returned as is.
// A request that is not CONNECT gets "ok".
type recordingProxy struct {
	ln         net.Listener
	realTarget string
	status     func(target string) int

	mu       sync.Mutex
	requests []recordedProxyRequest
	conns    atomic.Int32
	// lfOnly は応答の行を LF だけで区切る (規格に合わない proxy)。
	lfOnly atomic.Bool
}

type recordedProxyRequest struct {
	method, target, host, auth string
}

func newRecordingProxy(t *testing.T, realTarget string, status func(string) int, tlsCfg *tls.Config) *recordingProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	p := &recordingProxy{ln: ln, realTarget: realTarget, status: status}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.conns.Add(1)
			go p.serve(c)
		}
	}()
	return p
}

func (p *recordingProxy) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, recordedProxyRequest{
		method: req.Method, target: req.RequestURI, host: req.Host, auth: req.Header.Get("Proxy-Authorization"),
	})
	p.mu.Unlock()
	if req.Method != http.MethodConnect {
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		return
	}
	status := http.StatusOK
	if p.status != nil {
		status = p.status(req.RequestURI)
	}
	if status != http.StatusOK {
		// 多くの proxy と同じく、失敗の応答の後は接続を閉じる
		_, _ = fmt.Fprintf(c, "HTTP/1.1 %d %s\r\n\r\n", status, http.StatusText(status))
		return
	}
	established := "HTTP/1.1 200 Connection established\r\n\r\n"
	if p.lfOnly.Load() {
		established = "HTTP/1.1 200 Connection established\n\n"
	}
	dst, err := net.Dial("tcp", p.realTarget)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer func() { _ = dst.Close() }()
	_, _ = io.WriteString(c, established)
	go func() { _, _ = io.Copy(dst, br) }()
	_, _ = io.Copy(c, dst)
}

func (p *recordingProxy) seen() []recordedProxyRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]recordedProxyRequest(nil), p.requests...)
}

func (p *recordingProxy) connectTargets() []string {
	var out []string
	for _, r := range p.seen() {
		if r.method == http.MethodConnect {
			out = append(out, r.target)
		}
	}
	return out
}

// pinRig is a TLS target known as example.com (its certificate's name) and a
// client whose transport goes through a recording proxy.
type pinRig struct {
	target *httptest.Server
	port   string
	proxy  *recordingProxy
	client *http.Client
}

type pinRigOptions struct {
	// lookup resolves example.com. Default: 127.0.0.1.
	lookup lookupFunc
	status func(string) int
	family string
	// proxyScheme is "http" (default) or "https".
	proxyScheme string
	userinfo    string
	allowed     []string
	connectWait time.Duration
	// handlerDelay は宛先が応答するまでの待ち。
	handlerDelay time.Duration
	policies     HostPolicies
}

func newPinRig(t *testing.T, o pinRigOptions) *pinRig {
	t.Helper()
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(o.handlerDelay)
		_, _ = io.WriteString(w, "hello "+r.Host)
	}))
	t.Cleanup(target.Close)
	_, port, err := net.SplitHostPort(target.Listener.Addr().String())
	require.NoError(t, err)

	var proxyTLS *tls.Config
	if o.proxyScheme == "https" {
		proxyTLS = &tls.Config{Certificates: target.TLS.Certificates}
	}
	proxy := newRecordingProxy(t, target.Listener.Addr().String(), o.status, proxyTLS)

	lookup := o.lookup
	if lookup == nil {
		lookup = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
	}
	scheme := o.proxyScheme
	if scheme == "" {
		scheme = "http"
	}
	proxyURL := scheme + "://" + o.userinfo + proxy.ln.Addr().String()
	allowed := o.allowed
	if allowed == nil {
		allowed = []string{"127.0.0.0/8"}
	}
	tr := NewSSRFSafeTransport(allowed, WithProxy(proxyURL, nil), WithLookup(lookup), WithAddressFamily(o.family), withConnectWait(o.connectWait), WithHostPolicies(o.policies))
	// 宛先と https の proxy は、httptest の同じ証明書を使う。
	tr.TLSClientConfig = target.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	t.Cleanup(tr.CloseIdleConnections)
	return &pinRig{target: target, port: port, proxy: proxy, client: &http.Client{Transport: ProxyFailover(tr)}}
}

func (r *pinRig) get(t *testing.T, rawURL string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	require.NoError(t, err)
	resp, err := r.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func TestProxyConnect_SendsTheCheckedAddressInsteadOfTheName(t *testing.T) {
	r := newPinRig(t, pinRigOptions{})
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	// TLS の名前 (SNI) と Host は宛先のホスト名のまま
	assert.Equal(t, "hello example.com:"+r.port, body)
	reqs := r.proxy.seen()
	require.Len(t, reqs, 1)
	assert.Equal(t, http.MethodConnect, reqs[0].method)
	assert.Equal(t, "127.0.0.1:"+r.port, reqs[0].target, "proxy には名前ではなく IP を渡す")
	assert.Equal(t, "127.0.0.1:"+r.port, reqs[0].host)
}

func TestProxyConnect_AppliesTheAddressFamilyThroughTheProxy(t *testing.T) {
	dualStack := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("2001:db8::1")}, {IP: net.ParseIP("127.0.0.1")}}, nil
	}
	allowed := []string{"127.0.0.0/8", "2001:db8::/32"}

	t.Run("ipv4", func(t *testing.T) {
		r := newPinRig(t, pinRigOptions{lookup: dualStack, family: "ipv4", allowed: allowed})
		_, err := r.get(t, "https://example.com:"+r.port+"/")
		require.NoError(t, err)
		assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.proxy.connectTargets())
	})
	t.Run("ipv6", func(t *testing.T) {
		// proxy は IPv6 の宛先へつなげない (502)。IPv4 へは移らない
		r := newPinRig(t, pinRigOptions{lookup: dualStack, family: "ipv6", allowed: allowed, status: func(target string) int {
			if strings.HasPrefix(target, "[") {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}})
		_, err := r.get(t, "https://example.com:"+r.port+"/")
		require.Error(t, err)
		assert.Equal(t, []string{"[2001:db8::1]:" + r.port}, r.proxy.connectTargets())
	})
}

func TestProxyConnect_TriesTheNextAddressWhenTheProxyCannotReachOne(t *testing.T) {
	for _, tc := range []struct {
		name, scheme string
		status       int
	}{
		{"502", "http", http.StatusBadGateway},
		{"500 (tinyproxy)", "http", http.StatusInternalServerError},
		{"503", "http", http.StatusServiceUnavailable},
		{"504", "http", http.StatusGatewayTimeout},
		// つなぎ直すときに、https の proxy との TLS も張り直す
		{"502 over an https proxy", "https", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPinRig(t, pinRigOptions{
				lookup: func(context.Context, string) ([]net.IPAddr, error) {
					return []net.IPAddr{{IP: net.ParseIP("2001:db8::1")}, {IP: net.ParseIP("127.0.0.1")}}, nil
				},
				allowed:     []string{"127.0.0.0/8", "2001:db8::/32"},
				proxyScheme: tc.scheme,
				status: func(target string) int {
					if strings.HasPrefix(target, "[") {
						return tc.status
					}
					return http.StatusOK
				},
			})
			body, err := r.get(t, "https://example.com:"+r.port+"/")
			require.NoError(t, err)
			assert.Equal(t, "hello example.com:"+r.port, body)
			assert.Equal(t, []string{"[2001:db8::1]:" + r.port, "127.0.0.1:" + r.port}, r.proxy.connectTargets(), "解決の順に試す")
			assert.Equal(t, int32(2), r.proxy.conns.Load(), "失敗の後は proxy へつなぎ直す")
		})
	}
}

// 次の IP が残っている間に proxy が答えなければ、待ちを打ち切って次の IP を試す
// (proxy の Happy Eyeballs の代わり)。
func TestProxyConnect_MovesOnWhenTheProxyDoesNotAnswer(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			r := newPinRig(t, pinRigOptions{
				lookup: func(context.Context, string) ([]net.IPAddr, error) {
					return []net.IPAddr{{IP: net.ParseIP("127.0.0.2")}, {IP: net.ParseIP("127.0.0.1")}}, nil
				},
				proxyScheme: scheme,
				connectWait: 100 * time.Millisecond,
				status: func(target string) int {
					if strings.HasPrefix(target, "127.0.0.2:") {
						<-release
						return http.StatusGatewayTimeout
					}
					return http.StatusOK
				},
			})
			body, err := r.get(t, "https://example.com:"+r.port+"/")
			require.NoError(t, err)
			assert.Equal(t, "hello example.com:"+r.port, body)
			assert.Equal(t, []string{"127.0.0.2:" + r.port, "127.0.0.1:" + r.port}, r.proxy.connectTargets())
		})
	}
}

// 次の IP が残っていても、つながったトンネルには 1 つの IP の待ちを残さない
// (残すと、遅い応答や使い回した接続の読み込みがその時間で切れる)。
func TestProxyConnect_DoesNotKeepTheAttemptDeadlineOnTheTunnel(t *testing.T) {
	r := newPinRig(t, pinRigOptions{
		lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("127.0.0.2")}}, nil
		},
		// 1 つ目の IP は connectWait のうちに答える (-race の CI でも余裕を持たせる)。
		// 宛先の応答はそれより十分遅い。
		connectWait:  time.Second,
		handlerDelay: 2500 * time.Millisecond,
	})
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	assert.Equal(t, "hello example.com:"+r.port, body)
	assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.proxy.connectTargets())
}

// 答えを待ち切れずに次へ移り、proxy へつなぎ直せなかったら、待ち切れなかった
// ことと、つなぎ直せなかったことの両方を返す。
func TestProxyConnect_ReportsTheReopenFailureAfterAWaitRunsOut(t *testing.T) {
	// 最初の接続を受けたら listen をやめ、CONNECT には答えない proxy。待ちが
	// 尽きる前に listen をやめているので、つなぎ直しは必ず断られる。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	go func() {
		c, err := ln.Accept()
		_ = ln.Close()
		if err != nil {
			return
		}
		<-release
		_ = c.Close()
	}()
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.2")}, {IP: net.ParseIP("127.0.0.1")}}, nil
	}
	tr := NewSSRFSafeTransport([]string{"127.0.0.0/8"}, WithProxy("http://"+ln.Addr().String(), nil), WithLookup(lookup),
		withConnectWait(200*time.Millisecond), withLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(tr.CloseIdleConnections)
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Get("https://example.com/")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrDeadlineExceeded, "待ち切れなかったこと")
	assert.ErrorIs(t, err, syscall.ECONNREFUSED, "つなぎ直せなかったこと")
}

// 最後の IP では待ちを打ち切らない (net/http の CONNECT の待ちに任せる)。
func TestProxyConnect_WaitsForTheLastAddress(t *testing.T) {
	r := newPinRig(t, pinRigOptions{
		connectWait: 50 * time.Millisecond,
		status: func(string) int {
			time.Sleep(300 * time.Millisecond)
			return http.StatusOK
		},
	})
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	assert.Equal(t, "hello example.com:"+r.port, body)
}

// 行の区切りが LF だけの応答も受け付ける (net/http の ReadResponse と同じ)。
func TestProxyConnect_AcceptsAnAnswerWithBareLineFeeds(t *testing.T) {
	r := newPinRig(t, pinRigOptions{})
	r.proxy.lfOnly.Store(true)
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	assert.Equal(t, "hello example.com:"+r.port, body)
}

// net/http の書き込みが分かれても、head が揃ってから書き換えて送る。
func TestPinnedConnectConn_RewritesAHeadWrittenInPieces(t *testing.T) {
	client, proxy := net.Pipe()
	t.Cleanup(func() { _ = proxy.Close() })
	resolve := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("192.0.2.7")}}, nil
	}
	c := newPinnedConnectConn(context.Background(), client, nil, resolve, 0)
	t.Cleanup(func() { _ = c.Close() })
	got := make(chan *http.Request, 1)
	go func() {
		br := bufio.NewReader(proxy)
		req, err := http.ReadRequest(br)
		if err != nil {
			got <- nil
			return
		}
		got <- req
		_, _ = io.WriteString(proxy, "HTTP/1.1 200 OK\r\n\r\n")
	}()
	head := "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\nUser-Agent: x\r\n\r\n"
	for _, part := range []string{head[:10], head[10:40], head[40:]} {
		n, err := c.Write([]byte(part))
		require.NoError(t, err)
		require.Equal(t, len(part), n)
	}
	req := <-got
	require.NotNil(t, req)
	assert.Equal(t, "192.0.2.7:443", req.RequestURI)
	assert.Equal(t, "192.0.2.7:443", req.Host)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// net/http が CONNECT の待ちを打ち切って閉じたら、名前の解決も止める。
func TestPinnedConnectConn_CloseStopsTheResolution(t *testing.T) {
	client, proxy := net.Pipe()
	t.Cleanup(func() { _ = proxy.Close() })
	resolve := func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return nil, errors.New("resolution was not stopped")
		}
	}
	c := newPinnedConnectConn(context.Background(), client, nil, resolve, 0)
	done := make(chan error, 1)
	go func() {
		_, err := c.Write([]byte("CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"))
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, c.Close())
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Write did not return after Close")
	}
}

// 次の IP のために proxy へつなぎ直せなければ、前の IP への proxy の応答を返す。
func TestProxyConnect_ReturnsTheLastAnswerWhenTheProxyCannotBeReachedAgain(t *testing.T) {
	var r *pinRig
	r = newPinRig(t, pinRigOptions{
		lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.2")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		},
		status: func(string) int {
			// 最初の応答の前に proxy を止める
			_ = r.proxy.ln.Close()
			return http.StatusBadGateway
		},
	})
	_, err := r.get(t, "https://example.com:"+r.port+"/")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Bad Gateway")
	assert.Equal(t, []string{"127.0.0.2:" + r.port}, r.proxy.connectTargets())
}

func TestProxyConnect_DoesNotTryAnotherAddressWhenTheProxyRefuses(t *testing.T) {
	r := newPinRig(t, pinRigOptions{
		lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("127.0.0.2")}}, nil
		},
		status: func(string) int { return http.StatusForbidden },
	})
	_, err := r.get(t, "https://example.com:"+r.port+"/")
	require.Error(t, err)
	assert.Equal(t, []string{"127.0.0.1:" + r.port}, r.proxy.connectTargets(), "403 は宛先の IP を変えても同じ")
}

// tr.Proxy の検査の後に名前の応答が内部の IP へ変わっても (DNS rebinding)、
// proxy へは渡らない。
func TestProxyConnect_ChecksTheAddressItConnectsTo(t *testing.T) {
	var calls atomic.Int32
	r := newPinRig(t, pinRigOptions{lookup: func(context.Context, string) ([]net.IPAddr, error) {
		if calls.Add(1) == 1 {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}})
	_, err := r.get(t, "https://example.com:"+r.port+"/")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrSSRFBlocked), "%v", err)
	assert.Empty(t, r.proxy.connectTargets())
	assert.GreaterOrEqual(t, calls.Load(), int32(2))
}

func TestProxyConnect_HTTPSProxy(t *testing.T) {
	r := newPinRig(t, pinRigOptions{proxyScheme: "https", userinfo: "u:p@"})
	body, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	assert.Equal(t, "hello example.com:"+r.port, body)
	reqs := r.proxy.seen()
	require.Len(t, reqs, 1)
	assert.Equal(t, "127.0.0.1:"+r.port, reqs[0].target)
	assert.Equal(t, "Basic dTpw", reqs[0].auth, "proxy の認証は今どおり送る")
}

func TestProxyConnect_KeepsTheProxyAuthorization(t *testing.T) {
	r := newPinRig(t, pinRigOptions{userinfo: "u:p@"})
	_, err := r.get(t, "https://example.com:"+r.port+"/")
	require.NoError(t, err)
	reqs := r.proxy.seen()
	require.Len(t, reqs, 1)
	assert.Equal(t, "Basic dTpw", reqs[0].auth)
}

// 平文の http:// の宛先は、proxy へ URL をそのまま渡す (書き換えない)。
func TestProxyConnect_LeavesPlainHTTPRequestsAlone(t *testing.T) {
	r := newPinRig(t, pinRigOptions{})
	body, err := r.get(t, "http://example.com:"+r.port+"/path")
	require.NoError(t, err)
	assert.Equal(t, "ok", body)
	reqs := r.proxy.seen()
	require.Len(t, reqs, 1)
	assert.Equal(t, http.MethodGet, reqs[0].method)
	assert.Equal(t, "http://example.com:"+r.port+"/path", reqs[0].target)
}

func TestRewriteConnect(t *testing.T) {
	head := []byte("CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\nUser-Agent: x\r\nProxy-Authorization: Basic dTpw\r\n\r\n")
	got := string(rewriteConnect(head, "example.com:443", "[2001:db8::1]:443"))
	assert.Equal(t, "CONNECT [2001:db8::1]:443 HTTP/1.1\r\nHost: [2001:db8::1]:443\r\nUser-Agent: x\r\nProxy-Authorization: Basic dTpw\r\n\r\n", got)
}

// IDN の https の proxy には、net/http と同じく punycode の名前で TLS を張る
// (Unicode のままだと証明書の名前と合わない)。
func TestOpenProxy_SendsThePunycodeNameToAnIDNProxy(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	sni := make(chan string, 1)
	srv.TLS = &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		sni <- hello.ServerName
		return nil, nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	p := newProxyPool([]string{"https://プロキシ.example:3128"}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NotNil(t, p)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		require.Equal(t, "xn--nckua8gwd.example:3128", addr)
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	open := p.openProxy(p.endpoints[0], dial, "tcp", func() *tls.Config {
		return &tls.Config{InsecureSkipVerify: true} //nolint:gosec // 送った名前だけを見るテスト
	})
	conn, err := open(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	assert.Equal(t, "xn--nckua8gwd.example", <-sni)
}
