package safehttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRelay は中継 Worker の役。受けた要求を覚え、reply で答える。
type fakeRelay struct {
	srv  *httptest.Server
	hits atomic.Int32

	mu       sync.Mutex
	secrets  []string
	reqs     []relayedRequest
	authSeen []string
	reply    func(w http.ResponseWriter, r *http.Request)
}

type relayedRequest struct {
	method string
	path   string
	header http.Header
	body   string
}

func newFakeRelay(t *testing.T, secrets ...string) *fakeRelay {
	t.Helper()
	f := &fakeRelay{secrets: secrets}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.authSeen = append(f.authSeen, r.Header.Get(RelayHeaderAuth))
		ok := false
		for _, s := range f.secrets {
			if r.Header.Get(RelayHeaderAuth) == s {
				ok = true
			}
		}
		reply := f.reply
		if ok {
			f.reqs = append(f.reqs, relayedRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: string(b)})
		}
		f.mu.Unlock()
		if !ok {
			w.Header().Set(RelayHeaderError, relayErrAuth)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if reply != nil {
			reply(w, r)
			return
		}
		w.Header().Set(RelayHeaderOK, "ok")
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRelay) setReply(fn func(w http.ResponseWriter, r *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply = fn
}

func (f *fakeRelay) requests() []relayedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]relayedRequest(nil), f.reqs...)
}

func (f *fakeRelay) auths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.authSeen...)
}

func relayError(kind string, status int) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(RelayHeaderError, kind)
		w.WriteHeader(status)
	}
}

// platformError は Worker が動かなかったときの Cloudflare の応答 (目印が無い)。
func platformError(code int) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"https://developers.cloudflare.com/support/troubleshooting/http-status-codes/cloudflare-1xxx-errors/","error_code":`+itoa(code)+`}`)
	}
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			return string(b[i:])
		}
	}
}

// countingCounter は当日の件数を数える。err を返すようにもできる。
type countingCounter struct {
	mu   sync.Mutex
	days map[string]int64
	err  error
}

func (c *countingCounter) Incr(_ context.Context, day string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	if c.days == nil {
		c.days = map[string]int64{}
	}
	c.days[day]++
	return c.days[day], nil
}

func (c *countingCounter) get(day string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.days[day]
}

type relayRig struct {
	tr      *http.Transport
	routes  *Routes
	relay   *WorkersRelay
	worker  *fakeRelay
	net     *fakeNet
	clock   *manualClock
	logs    *syncBuffer
	counter *countingCounter
}

type relayRigOptions struct {
	entries  []string
	secrets  []string
	purposes []Purpose
	prefer   []Purpose
	limit    int64
	bypass   []string
	allowed  []string
	endpoint string
	policies HostPolicies
}

func newRelayRig(t *testing.T, w *fakeRelay, o relayRigOptions) *relayRig {
	t.Helper()
	r := &relayRig{worker: w, net: newFakeNet(), clock: newManualClock(), logs: &syncBuffer{}, counter: &countingCounter{}}
	logger := slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if o.secrets == nil {
		o.secrets = []string{"s1"}
	}
	if o.purposes == nil {
		o.purposes = []Purpose{PurposeDeliver}
	}
	if o.endpoint == "" {
		o.endpoint = w.srv.URL
	}
	relayTr := &http.Transport{DialContext: r.net.dial}
	t.Cleanup(relayTr.CloseIdleConnections)
	relay, err := NewWorkersRelay(WorkersRelayConfig{
		Endpoint:               o.endpoint,
		Secrets:                o.secrets,
		Purposes:               o.purposes,
		PreferFor:              o.prefer,
		DailyLimit:             o.limit,
		Counter:                r.counter,
		Transport:              relayTr,
		AllowedPrivateNetworks: o.allowed,
		BypassHosts:            o.bypass,
		Lookup:                 remoteLookup,
		Now:                    r.clock.Now,
		Logger:                 logger,
	})
	require.NoError(t, err)
	r.relay = relay
	r.routes, err = NewRoutes(o.entries, withClock(r.clock.Now), withLogger(logger), WithHostPolicies(o.policies))
	require.NoError(t, err)
	r.tr = NewSSRFSafeTransport(o.allowed,
		WithRoutes(r.routes, o.bypass),
		WithLookup(remoteLookup),
		withClock(r.clock.Now),
		withDial(r.net.dial),
		withLogger(logger),
		WithHostPolicies(o.policies),
	)
	t.Cleanup(r.tr.CloseIdleConnections)
	return r
}

func (r *relayRig) client(p Purpose) *http.Client {
	return &http.Client{Transport: TagPurpose(RouteFailover(r.tr, r.routes, r.relay), p), Timeout: 5 * time.Second}
}

func postDelivery(t *testing.T, c *http.Client, u string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader([]byte(`{"type":"Create"}`)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Accept", "application/activity+json")
	req.Header.Set("Date", "Mon, 30 Nov 2026 00:00:00 GMT")
	req.Header.Set("Digest", "SHA-256=abc")
	req.Header.Set("Signature", `keyId="https://local.example/users/1#main-key",headers="(request-target) date host digest",signature="x"`)
	// 宛先へ渡す要求に紛れた目印は、Worker へ送る前に消す。
	req.Header.Set(RelayHeaderURL, "https://evil.example/")
	req.Header.Set(RelayHeaderError, "forged")
	resp, err := c.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	return resp, err
}

const relayDownLog = `level=WARN msg="safehttp: relay worker is unavailable`

// プロキシが止まっていると、配送を中継 Worker で送る。要求は書き換えて送り、
// 署名したヘッダーと body はそのまま渡す。
func TestRouteFailover_RelaysWhenTheProxyIsDown(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set(RelayHeaderOK, "ok")
		rw.Header().Set("X-From-Destination", "1")
		rw.WriteHeader(http.StatusAccepted)
	})
	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}})
	r.net.setDown(a.addr(), true)
	c := r.client(PurposeDeliver)

	resp, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, "1", resp.Header.Get("X-From-Destination"))
	assert.Empty(t, resp.Header.Get(RelayHeaderOK), "中継の目印は呼び出し元へ渡さない")

	reqs := w.requests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "/relay", got.path)
	assert.Equal(t, "https://remote.example/inbox", got.header.Get(RelayHeaderURL))
	assert.Equal(t, "s1", got.header.Get(RelayHeaderAuth))
	assert.Equal(t, "application/problem+json", got.header.Get("Accept"))
	assert.Equal(t, "application/activity+json", got.header.Get(RelayHeaderAccept))
	assert.Empty(t, got.header.Get(RelayHeaderError), "元の要求の目印は消す")
	for _, h := range []string{"Date", "Digest", "Signature", "Content-Type"} {
		assert.NotEmpty(t, got.header.Get(h), h)
	}
	assert.Equal(t, `{"type":"Create"}`, got.body)

	// 止まったプロキシは次の要求で避け、そのまま中継を使う。
	_, err = postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, int32(2), w.hits.Load())
	assert.Equal(t, 1, r.net.dialCount(a.addr()))
	assert.Equal(t, int32(0), a.hits.Load())
}

// プロキシが動いていれば、後ろに置いた中継は使わない。
func TestRouteFailover_PrefersTheProxyBeforeTheRelay(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), a.hits.Load(), "CONNECT はプロキシへ")
	assert.Equal(t, int32(0), w.hits.Load())
}

// purposes に無い用途、http の宛先、IP リテラルの宛先、GET/POST 以外は中継を使わない。
func TestRouteFailover_UsesTheRelayOnlyForEligibleRequests(t *testing.T) {
	cases := []struct {
		name    string
		purpose Purpose
		method  string
		url     string
	}{
		{"purpose not listed", PurposeFetch, http.MethodGet, "https://remote.example/note"},
		{"http destination", PurposeDeliver, http.MethodPost, "http://remote.example/inbox"},
		{"ip literal", PurposeDeliver, http.MethodPost, "https://93.184.215.14/inbox"},
		{"localhost", PurposeDeliver, http.MethodPost, "https://foo.localhost/inbox"},
		{"method", PurposeDeliver, http.MethodPut, "https://remote.example/inbox"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestProxy(t, nil)
			w := newFakeRelay(t, "s1")
			r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}})
			r.net.setDown(a.addr(), true)
			req, err := http.NewRequest(tc.method, tc.url, strings.NewReader("x"))
			require.NoError(t, err)
			resp, err := r.client(tc.purpose).Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			require.Error(t, err, "止まったプロキシしか残らない")
			assert.Equal(t, int32(0), w.hits.Load())
		})
	}
}

// 中継が「宛先へ届く前」と返したら次の経路で送り直す。宛先の問題なので、中継は
// 止めない。
func TestRouteFailover_ResendsWhenTheRelayCouldNotReachTheDestination(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(relayError(relayErrUnreachable, http.StatusBadGateway))
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), w.hits.Load())
	assert.Equal(t, int32(1), a.hits.Load(), "次の経路 (プロキシ) で送り直す")

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(2), w.hits.Load(), "中継は止めない")
	assert.NotContains(t, r.logs.String(), relayDownLog)
}

// Worker への接続の失敗では送り直し、中継を止まったとみなす。30 秒たったら
// 1 本の要求で試し直す。
func TestRouteFailover_MarksTheRelayDownOnItsOwnFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r *relayRig)
	}{
		{"connect", func(r *relayRig) { r.net.setDown(r.worker.srv.Listener.Addr().String(), true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestProxy(t, nil)
			w := newFakeRelay(t, "s1")
			r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
			tc.setup(r)
			c := r.client(PurposeDeliver)

			_, _ = postDelivery(t, c, "https://remote.example/inbox")
			assert.Equal(t, int32(1), a.hits.Load(), "次の経路で送り直す")
			assert.Equal(t, 1, strings.Count(r.logs.String(), relayDownLog))

			relayDials := r.net.dialCount(w.srv.Listener.Addr().String())
			hits := w.hits.Load()
			_, _ = postDelivery(t, c, "https://remote.example/inbox")
			assert.Equal(t, relayDials, r.net.dialCount(w.srv.Listener.Addr().String()), "止まっている間は使わない")
			assert.Equal(t, hits, w.hits.Load())
			assert.Equal(t, int32(2), a.hits.Load())

			// 戻ったら、試し直しの期限の後に使う。
			r.net.setDown(w.srv.Listener.Addr().String(), false)
			w.setReply(nil)
			r.clock.Advance(proxyRetryAfter)
			resp, err := postDelivery(t, c, "https://remote.example/inbox")
			require.NoError(t, err)
			assert.Equal(t, http.StatusAccepted, resp.StatusCode)
			assert.Contains(t, r.logs.String(), `msg="safehttp: relay worker is available again"`)
			// 戻ったら、期限を待たずに次の要求からまた使う。
			hits = w.hits.Load()
			_, err = postDelivery(t, c, "https://remote.example/inbox")
			require.NoError(t, err)
			assert.Equal(t, hits+1, w.hits.Load())
		})
	}
}

// 届いたか分からない失敗は送り直さない。
func TestRouteFailover_DoesNotResendWhenDeliveryIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reply    func(w http.ResponseWriter, r *http.Request)
		markDown bool
	}{
		{"worker unknown", relayError("unknown", http.StatusBadGateway), false},
		{"platform error", platformError(1102), true},
		{"plain 502", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestProxy(t, nil)
			w := newFakeRelay(t, "s1")
			w.setReply(tc.reply)
			r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})

			_, err := postDelivery(t, r.client(PurposeDeliver), "https://remote.example/inbox")
			require.ErrorIs(t, err, ErrRelayUnknown)
			assert.Equal(t, int32(0), a.hits.Load(), "送り直さない")
			assert.Equal(t, tc.markDown, strings.Contains(r.logs.String(), relayDownLog))
		})
	}
}

// Cloudflare の 1 日の上限 (1027) では送り直し、UTC の 0 時まで中継を使わない。
func TestRouteFailover_StopsTheRelayForTheDayOnCloudflareQuota(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(platformError(relayQuotaErrorCode))
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, limit: 100})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), a.hits.Load(), "次の経路で送り直す")
	assert.Contains(t, r.logs.String(), "sent=1\n", "自分が送った件数を記録に出す")

	r.clock.Advance(time.Hour)
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), w.hits.Load(), "同じ日のうちは使わない")

	w.setReply(nil)
	r.clock.Advance(24 * time.Hour)
	resp, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode, "次の日には使う")
}

// 当日の件数がしきい値を超えたら、中継を使わない。数え損ねたら使い続ける。
func TestRouteFailover_RespectsTheDailyLimit(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, limit: 2})
	c := r.client(PurposeDeliver)
	day := relayDay(r.clock.Now())

	for range 2 {
		resp, err := postDelivery(t, c, "https://remote.example/inbox")
		require.NoError(t, err)
		assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	}
	assert.Equal(t, int32(2), w.hits.Load())
	assert.Equal(t, int32(0), a.hits.Load())

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(2), w.hits.Load(), "しきい値を超えたら Worker へ送らない")
	assert.Equal(t, int32(1), a.hits.Load(), "次の経路で送る")
	assert.Equal(t, int64(3), r.counter.get(day))

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int64(3), r.counter.get(day), "使い切った日は数えに行かない")
	assert.Contains(t, r.logs.String(), "reached the daily limit")

	// 数え損ねても使う (Cloudflare の上限は 1027 で分かる)。
	r.clock.Advance(24 * time.Hour)
	r.counter.mu.Lock()
	r.counter.err = errors.New("redis down")
	r.counter.mu.Unlock()
	for range 2 {
		resp, err := postDelivery(t, c, "https://remote.example/inbox")
		require.NoError(t, err)
		assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	}
	assert.Equal(t, 1, strings.Count(r.logs.String(), "could not count the requests"), "warn は 1 分に 1 行")
}

// 中継の経路でも、内部の IP へ解決される宛先は送らない。
func TestRouteFailover_RelayRejectsPrivateDestinations(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})

	_, err := postDelivery(t, r.client(PurposeDeliver), "https://internal.example/inbox")
	require.ErrorIs(t, err, ErrSSRFBlocked)
	assert.Equal(t, int32(0), w.hits.Load())
	assert.Equal(t, int32(0), a.hits.Load(), "検査で断った要求は送り直さない")
}

// IP リテラルの宛先は、中継の経路に渡されても名前解決の前に断る。
func TestWorkersRelay_RoundTripRefusesLiteralHosts(t *testing.T) {
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, "http://127.0.0.1:1"}})
	for _, u := range []string{"https://10.0.0.5/inbox", "https://127.1/inbox", "https://localhost/inbox", "https://internal.example/inbox"} {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		require.NoError(t, err)
		_, err = r.relay.roundTrip(req)
		require.ErrorIs(t, err, ErrSSRFBlocked, u)
	}
	assert.Equal(t, int32(0), w.hits.Load())
}

// シークレットを Worker が断ったら、もう 1 つで送り直し、以後はそれを使う。
// どちらも断られたら、中継を止まったとみなして次の経路へ回す。
func TestWorkersRelay_RotatesSecrets(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "new")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, secrets: []string{"old", "new"}})
	c := r.client(PurposeDeliver)

	resp, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	require.Len(t, w.requests(), 1)
	assert.Equal(t, `{"type":"Create"}`, w.requests()[0].body, "送り直しでも body を巻き戻す")

	_, err = postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, []string{"old", "new", "new"}, w.auths())

	w.mu.Lock()
	w.secrets = []string{"other"}
	w.mu.Unlock()
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), a.hits.Load(), "どちらも断られたら次の経路へ")
	assert.Contains(t, r.logs.String(), relayDownLog)
}

// proxyBypassHosts の宛先は直接つなぎ、経路を選ばない。
func TestRouteFailover_BypassHostsGoDirect(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	dest := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(dest.Close)
	_, port, _ := net.SplitHostPort(dest.Listener.Addr().String())
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, bypass: []string{"bypass.example"}})
	r.tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, dest.Listener.Addr().String())
	}
	code, err := doGet(r.client(PurposeDeliver), "http://bypass.example:"+port+"/")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, code)
	assert.Equal(t, int32(0), w.hits.Load())
	assert.Equal(t, int32(0), a.hits.Load())
}

// どの経路も使えないとき、最初の要求は止まったプロキシへ送る (直接はつながない)。
// 中継が止まっていれば、中継へは送らない。
func TestRouteFailover_NeverConnectsDirectly(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}})
	r.net.setDown(a.addr(), true)
	r.net.setDown(w.srv.Listener.Addr().String(), true)
	c := r.client(PurposeDeliver)

	_, err := postDelivery(t, c, "https://remote.example/inbox")
	require.Error(t, err)
	_, err = postDelivery(t, c, "https://remote.example/inbox")
	require.Error(t, err)
	assert.Equal(t, 2, r.net.dialCount(a.addr()), "期限前でも、止まったプロキシへ 1 回だけつなぎに行く")
	assert.Equal(t, 1, r.net.dialCount(w.srv.Listener.Addr().String()), "止まった中継へは送らない")
	assert.Equal(t, 0, r.net.dialCount("remote.example:443"))
}

// body を巻き戻せない要求は送り直さない。
func TestRouteFailover_DoesNotResendAnUnrewindableBody(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(relayError(relayErrUnreachable, http.StatusBadGateway))
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	req, err := http.NewRequest(http.MethodPost, "https://remote.example/inbox", io.NopCloser(strings.NewReader("x")))
	require.NoError(t, err)
	req.GetBody = nil
	req.ContentLength = 1
	_, err = r.client(PurposeDeliver).Do(req)
	assert.Equal(t, int32(1), w.hits.Load(), "中継へは送る")
	require.Error(t, err)
	assert.Equal(t, int32(0), a.hits.Load())
}

func TestNewRoutes(t *testing.T) {
	r, err := NewRoutes([]string{"http://a.example:3128", RelayRouteName, "http://b.example:3128"})
	require.NoError(t, err)
	assert.True(t, r.HasRelay())
	assert.Equal(t, 1, r.relayAt)

	r, err = NewRoutes([]string{"http://a.example:3128"})
	require.NoError(t, err)
	assert.False(t, r.HasRelay(), "一覧に無ければ使わない")

	_, err = NewRoutes([]string{RelayRouteName, "http://a.example:3128", RelayRouteName})
	require.Error(t, err)
	_, err = NewRoutes([]string{RelayRouteName})
	require.Error(t, err, "プロキシが要る")

	// 同じアドレスの proxy は、中継の位置を数える前に捨てる (#4509)。数えた後で
	// 捨てると、中継が書いた位置より後ろへずれるか、選ばれなくなる。
	for _, tc := range []struct {
		entries []string
		relayAt int
		addrs   []string
	}{
		{[]string{"http://a.example:3128", "http://a.example:3128", RelayRouteName}, 1, []string{"a.example:3128"}},
		{[]string{"http://a.example:3128", "http://b.example:3128", "socks5://a.example:3128", RelayRouteName, "http://c.example:3128"}, 2,
			[]string{"a.example:3128", "b.example:3128", "c.example:3128"}},
	} {
		r, err := NewRoutes(tc.entries, withLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		require.NoError(t, err)
		assert.Equal(t, tc.relayAt, r.relayAt, tc.entries)
		var addrs []string
		for _, ep := range r.pool.endpoints {
			addrs = append(addrs, ep.addr)
		}
		assert.Equal(t, tc.addrs, addrs, tc.entries)
	}
}

// WithProxies を後から渡すと、WithRoutes を打ち消す (中継 Worker への Transport を
// 外向きの共通の設定から組むため)。
func TestWithProxies_OverridesRoutes(t *testing.T) {
	r, err := NewRoutes([]string{"http://a.example:3128", RelayRouteName})
	require.NoError(t, err)
	tr := NewSSRFSafeTransport(nil, WithRoutes(r, nil), WithProxies(nil, nil))
	assertNoProxy(t, tr, "プロキシを使わない")
	tr = NewSSRFSafeTransport(nil, WithRoutes(r, nil))
	assert.NotNil(t, tr.Proxy)
}

func TestNewWorkersRelay_RejectsBadConfig(t *testing.T) {
	for _, cfg := range []WorkersRelayConfig{
		{Endpoint: "relay.example", Secrets: []string{"s"}, Transport: http.DefaultTransport},
		{Endpoint: "ftp://relay.example", Secrets: []string{"s"}, Transport: http.DefaultTransport},
		{Endpoint: "https://relay.example", Transport: http.DefaultTransport},
		{Endpoint: "https://relay.example", Secrets: []string{"s"}},
	} {
		_, err := NewWorkersRelay(cfg)
		require.Error(t, err)
	}
}

func TestRouteFailover_WithoutRelayIsProxyFailover(t *testing.T) {
	relay, err := NewWorkersRelay(WorkersRelayConfig{Endpoint: "https://relay.example", Secrets: []string{"s"}, Transport: http.DefaultTransport})
	require.NoError(t, err)
	without, err := NewRoutes([]string{"http://a.example:3128"})
	require.NoError(t, err)
	with, err := NewRoutes([]string{"http://a.example:3128", RelayRouteName})
	require.NoError(t, err)
	for _, rt := range []http.RoundTripper{
		RouteFailover(http.DefaultTransport, without, relay),
		RouteFailover(http.DefaultTransport, with, nil),
		RouteFailover(http.DefaultTransport, nil, relay),
	} {
		_, ok := rt.(*proxyFailover)
		assert.True(t, ok)
	}
	_, ok := RouteFailover(http.DefaultTransport, with, relay).(*routeFailover)
	assert.True(t, ok)
}

func TestRelayPlatformErrorCode(t *testing.T) {
	assert.Equal(t, 1027, relayPlatformErrorCode([]byte(`{"error_code":1027}`)))
	assert.Equal(t, 0, relayPlatformErrorCode([]byte(`<html>`)))
}

// 中継が受けない宛先 (IP リテラル) は、中継の前にあっても次の経路で送る。
// 中継の経路で断って失敗させない。
func TestRouteFailover_SkipsTheRelayForLiteralHosts(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	_, _ = postDelivery(t, r.client(PurposeDeliver), "https://93.184.215.14/inbox")
	assert.Equal(t, int32(0), w.hits.Load())
	assert.Equal(t, int32(1), a.hits.Load(), "プロキシへ送る")
}

// https のプロキシとの握手の失敗は、プロキシを止まったとみなさないが、その要求
// では除いて次の経路 (中継) で送る。除かないと同じプロキシを試し続ける。
func TestRouteFailover_ExcludesAProxyWhoseHandshakeFailed(t *testing.T) {
	tlsProxy := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusOK) }))
	t.Cleanup(tlsProxy.Close)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{tlsProxy.URL, RelayRouteName}})
	r.tr.TLSClientConfig = &tls.Config{RootCAs: x509.NewCertPool()}

	resp, err := postDelivery(t, r.client(PurposeDeliver), "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, 1, r.net.dialCount(tlsProxy.Listener.Addr().String()))
	assert.Equal(t, int32(1), w.hits.Load())
}

// proxyBypassHosts の宛先は、止まったプロキシの試し直しの番を使わない。
func TestRouteFailover_BypassHostsKeepTheRetryOfADownProxy(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	dest := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(dest.Close)
	_, port, _ := net.SplitHostPort(dest.Listener.Addr().String())
	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}, bypass: []string{"bypass.example"}})
	r.net.setDown(a.addr(), true)
	c := r.client(PurposeDeliver)

	_, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, 1, r.net.dialCount(a.addr()))

	r.clock.Advance(proxyRetryAfter)
	direct := &http.Client{Transport: TagPurpose(RouteFailover(r.tr, r.routes, r.relay), PurposeDeliver), Timeout: 5 * time.Second}
	r.tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "bypass.example:") {
			var d net.Dialer
			return d.DialContext(ctx, network, dest.Listener.Addr().String())
		}
		return r.net.dial(ctx, network, addr)
	}
	code, err := doGet(direct, "http://bypass.example:"+port+"/")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, code)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, 2, r.net.dialCount(a.addr()), "試し直しの番は次の配送が使う")
}

// Worker が要求ごとに断ったもの (input) は次の経路で送り直すが、中継は止めない。
// 止めると、宛先を選べる相手が中継を止め続けられる。
func TestRouteFailover_ResendsWithoutStoppingTheRelayOnInput(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(relayError(relayErrInput, http.StatusRequestEntityTooLarge))
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), a.hits.Load(), "次の経路で送り直す")
	w.setReply(nil)
	resp, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode, "次の要求もすぐに中継を使う")
	assert.NotContains(t, r.logs.String(), relayDownLog)
}

// Worker が断る形 (URL の認証情報、長さの分からない body) は中継へ送らない。
func TestRouteFailover_SkipsTheRelayForRequestsTheWorkerRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  func(t *testing.T) *http.Request
	}{
		{"credentials", func(t *testing.T) *http.Request {
			req, err := http.NewRequest(http.MethodPost, "https://u:p@remote.example/inbox", strings.NewReader("x"))
			require.NoError(t, err)
			return req
		}},
		{"zero length with a body", func(t *testing.T) *http.Request {
			req, err := http.NewRequest(http.MethodPost, "https://remote.example/inbox", io.NopCloser(strings.NewReader("x")))
			require.NoError(t, err)
			return req
		}},
		{"unknown length", func(t *testing.T) *http.Request {
			req, err := http.NewRequest(http.MethodPost, "https://remote.example/inbox", io.NopCloser(strings.NewReader("x")))
			require.NoError(t, err)
			req.ContentLength = -1
			return req
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestProxy(t, nil)
			w := newFakeRelay(t, "s1")
			r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
			resp, _ := r.client(PurposeDeliver).Do(tc.req(t))
			if resp != nil {
				_ = resp.Body.Close()
			}
			assert.Equal(t, int32(0), w.hits.Load())
			assert.Equal(t, int32(1), a.hits.Load())
		})
	}
}

// allowedPrivateNetworks で許した内部の宛先は、中継へ出さずに次の経路で送る。
func TestRouteFailover_KeepsAllowedPrivateDestinationsOffTheRelay(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, allowed: []string{"10.0.0.0/8"}})
	_, _ = postDelivery(t, r.client(PurposeDeliver), "https://internal.example/inbox")
	assert.Equal(t, int32(0), w.hits.Load())
	assert.Equal(t, int32(1), a.hits.Load(), "許した内部の宛先はプロキシで送る")
}

// 中継へ出さずに次の経路へ回した要求 (許した内部の宛先) は、取った試し直しの
// 番を返す。次の要求がすぐ試し直す。
func TestWorkersRelay_PrecheckGivesBackTheRetry(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, allowed: []string{"10.0.0.0/8"}})
	r.net.setDown(w.srv.Listener.Addr().String(), true)
	c := r.client(PurposeDeliver)
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	require.Contains(t, r.logs.String(), relayDownLog)

	r.net.setDown(w.srv.Listener.Addr().String(), false)
	r.clock.Advance(proxyRetryAfter)
	_, _ = postDelivery(t, c, "https://internal.example/inbox")
	require.Equal(t, int32(2), a.hits.Load(), "許した内部の宛先はプロキシで送る")
	resp, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode, "試し直しの番は残っている")
}

// 並行した要求が使うシークレットを切り替えても、1 つの要求は起点から順に試し、
// 同じシークレットを 2 度送らない。
func TestWorkersRelay_TriesEachSecretOnceFromItsStart(t *testing.T) {
	w := newFakeRelay(t, "new")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, "http://127.0.0.1:1"}, secrets: []string{"old", "new"}})
	// 1 回目の送信の後に、別の要求が添字を切り替えた形にする。
	w.setReply(nil)
	first := true
	w.mu.Lock()
	w.secrets = []string{"new"}
	w.mu.Unlock()
	r.relay.next = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if first {
			first = false
			r.relay.secret.Store(1)
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	req, err := http.NewRequestWithContext(WithPurpose(context.Background(), PurposeDeliver), http.MethodGet, "https://remote.example/x", nil)
	require.NoError(t, err)
	resp, err := r.relay.roundTrip(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, []string{"old", "new"}, w.auths())
}

// Worker へ要求を書いた後に切れたら、届いたか分からないので送り直さず、中継も
// 止めない。
func TestRouteFailover_DoesNotResendAfterWritingToTheWorker(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(func(rw http.ResponseWriter, _ *http.Request) {
		conn, _, err := rw.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})

	_, err := postDelivery(t, r.client(PurposeDeliver), "https://remote.example/inbox")
	require.Error(t, err)
	var nd *errRelayNotDelivered
	assert.False(t, errors.As(err, &nd))
	assert.Equal(t, int32(1), w.hits.Load())
	assert.Equal(t, int32(0), a.hits.Load(), "送り直さない")
	assert.NotContains(t, r.logs.String(), relayDownLog)
}

// endpoint のパスか Worker の版が合わない (protocol) と、中継を止めて Warn を出す。
func TestRouteFailover_StopsTheRelayOnProtocolErrors(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(relayError(relayErrProtocol, http.StatusNotFound))
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), a.hits.Load(), "次の経路で送り直す")
	assert.Contains(t, r.logs.String(), relayDownLog)
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), w.hits.Load(), "止まっている間は使わない")
}

// 経路を選ぶ前に宛先を検査する。どの経路でも断る宛先は、止まったプロキシの
// 試し直しの番を使わない。
func TestRouteFailover_ChecksTheDestinationBeforeChoosingARoute(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}})
	r.net.setDown(a.addr(), true)
	c := r.client(PurposeDeliver)
	_, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	require.Equal(t, 1, r.net.dialCount(a.addr()))

	r.net.setDown(a.addr(), false)
	r.clock.Advance(proxyRetryAfter)
	_, err = postDelivery(t, c, "https://internal.example/inbox")
	require.ErrorIs(t, err, ErrSSRFBlocked)
	assert.Equal(t, 1, r.net.dialCount(a.addr()))
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, 2, r.net.dialCount(a.addr()), "試し直しの番は次の要求が使う")
}

// 宛先の検査で断った要求が番を返すのは、自分の取った番だけ。後から別の要求が
// 止まったとみなした待ちは消さない。
func TestWorkersRelay_ReleaseRetryKeepsOthersDown(t *testing.T) {
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, "http://127.0.0.1:1"}})
	r.relay.markDown("test", nil)
	r.clock.Advance(proxyRetryAfter)
	att := newProxyAttempt()
	require.True(t, r.relay.usable(att))
	r.clock.Advance(time.Second)
	r.relay.markDown("again", nil)
	r.relay.releaseRetry(context.WithValue(context.Background(), proxyAttemptKey{}, att))
	assert.False(t, r.relay.usable(nil), "別の要求の待ちを消さない")

	r.clock.Advance(proxyRetryAfter)
	att = newProxyAttempt()
	require.True(t, r.relay.usable(att))
	r.relay.releaseRetry(context.WithValue(context.Background(), proxyAttemptKey{}, att))
	assert.True(t, r.relay.usable(nil), "自分の番は返す")
	r.relay.releaseRetry(context.Background())
}

// viaProxy: Worker への接続もプロキシを通すとき、宛先への経路で留めたプロキシ
// (止まって除いたもの) を持ち込まず、使えるプロキシを選び直す。
func TestWorkersRelay_ViaProxyDoesNotReuseTheDestinationsProxy(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	// b は平文の要求を Worker へ転送する forward proxy。
	var bHits atomic.Int32
	b := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		bHits.Add(1)
		if !req.URL.IsAbs() {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		out := req.Clone(req.Context())
		out.RequestURI = ""
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			rw.Header()[k] = v
		}
		rw.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(rw, resp.Body)
	}))
	t.Cleanup(b.Close)

	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName, b.URL}})
	relayTr := NewSSRFSafeTransport([]string{"127.0.0.0/8"},
		WithRoutes(r.routes, nil),
		WithLookup(remoteLookup),
		withClock(r.clock.Now),
		withDial(r.net.dial),
	)
	t.Cleanup(relayTr.CloseIdleConnections)
	r.relay.next = relayTr
	r.net.setDown(a.addr(), true)

	resp, err := postDelivery(t, r.client(PurposeDeliver), "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, int32(1), w.hits.Load())
	assert.Equal(t, int32(1), bHits.Load(), "Worker へは使えるプロキシ (b) を通す")
	assert.Equal(t, 1, r.net.dialCount(a.addr()), "止まった a を Worker への接続で使わない")
}

func getNote(t *testing.T, c *http.Client, u string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/activity+json")
	resp, err := c.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

// preferFor に挙げた用途は、プロキシが動いていても中継を先に使う。挙げていない
// 用途は proxies の並びのまま、プロキシを先に使う (#4413)。
func TestRouteFailover_PreferForMovesTheRelayFirstPerPurpose(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{
		entries:  []string{a.srv.URL, RelayRouteName},
		purposes: []Purpose{PurposeDeliver, PurposeFetch},
		prefer:   []Purpose{PurposeDeliver},
	})

	resp, err := postDelivery(t, r.client(PurposeDeliver), "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, int32(1), w.hits.Load(), "配送は中継を先に使う")
	assert.Equal(t, int32(0), a.hits.Load())

	getNote(t, r.client(PurposeFetch), "https://remote.example/note")
	assert.Equal(t, int32(1), w.hits.Load(), "取得はプロキシを先に使う")
	assert.Equal(t, int32(1), a.hits.Load())

	// プロキシが止まれば、取得も後ろの中継を使う。
	r.net.setDown(a.addr(), true)
	getNote(t, r.client(PurposeFetch), "https://remote.example/note")
	assert.Equal(t, int32(2), w.hits.Load(), "取得の予備として中継を使う")
	reqs := w.requests()
	require.Len(t, reqs, 2)
	assert.Equal(t, http.MethodGet, reqs[1].method)
	assert.Equal(t, "https://remote.example/note", reqs[1].header.Get(RelayHeaderURL))
}

// 中継を先に使う用途でも、中継が使えなければ proxies の並びのとおりに
// プロキシを試す。繰り上げるのは中継だけで、プロキシ同士の順番は変えない。
func TestRouteFailover_PreferForFallsBackToTheProxiesInOrder(t *testing.T) {
	a := newTestProxy(t, nil)
	b := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(relayError(relayErrUnreachable, http.StatusBadGateway))
	r := newRelayRig(t, w, relayRigOptions{
		entries: []string{a.srv.URL, b.srv.URL, RelayRouteName},
		prefer:  []Purpose{PurposeDeliver},
		limit:   2,
	})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(1), w.hits.Load(), "先に中継へ送る")
	assert.Equal(t, int32(1), a.hits.Load(), "届かなければ先頭のプロキシで送り直す")
	assert.Equal(t, int32(0), b.hits.Load())

	// 日の上限に達したら、中継を飛ばして先頭のプロキシから使う。
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(2), w.hits.Load(), "上限を超えたら Worker へ送らない")
	assert.Equal(t, int32(3), a.hits.Load())
	assert.Equal(t, int32(0), b.hits.Load())
}

// purposes に無い用途は、preferFor に挙げても中継を使わない。
func TestRouteFailover_PreferForNeedsThePurpose(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{
		entries:  []string{a.srv.URL, RelayRouteName},
		purposes: []Purpose{PurposeDeliver},
		prefer:   []Purpose{PurposeDeliver, PurposeFetch},
	})
	getNote(t, r.client(PurposeFetch), "https://remote.example/note")
	assert.Equal(t, int32(0), w.hits.Load())
	assert.Equal(t, int32(1), a.hits.Load())
}

// 数え損ねた日の警告に、前の日の件数を出さない。
func TestRouteFailover_QuotaWarningDoesNotCarryYesterdaysCount(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}, limit: 100})
	c := r.client(PurposeDeliver)
	_, _ = postDelivery(t, c, "https://remote.example/inbox")

	r.clock.Advance(24 * time.Hour)
	r.counter.mu.Lock()
	r.counter.err = errors.New("redis down")
	r.counter.mu.Unlock()
	w.setReply(platformError(relayQuotaErrorCode))
	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Contains(t, r.logs.String(), "sent=0\n")
}

// Worker は宛先の URL を WHATWG の形に直して送る。直ると変わる URL を中継で送ると、
// 署名した host と (request-target) が実際の要求とずれるので、書いたとおりに送る
// プロキシへ回す。期待値は Node.js の new URL(url).href で確かめた。
func TestRelaySendsURLAsIs(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://remote.example/inbox":                          true,
		"https://remote.example":                                true,
		"https://remote.example?a=b":                            true,
		"https://remote.example:8443/inbox":                     true,
		"https://xn--r8jz45g.example/inbox":                     true,
		"https://a_b.remote.example/users/1/inbox":              true,
		"https://remote.example//double//slash/":                true,
		"https://remote.example/a/..b/...":                      true,
		"https://remote.example/%2f%41%zz":                      false, // url.Parse が読めない
		"https://remote.example/%2f%41/~a!$&'()*+,;=:@[]":       true,
		"https://remote.example/a%20b?q=%22a%22&r={}|^`~!()*[]": true,

		"https://Remote.example/inbox":      false,
		"https://remote.example:443/inbox":  false,
		"https://remote.example:0843/inbox": false,
		"https://remote.example:/inbox":     false,
		"https://r%65mote.example/inbox":    false,
		"https://リモート.example/inbox":        false,
		"https://remote.example/./inbox":    false,
		"https://remote.example/a/../inbox": false,
		"https://remote.example/a/%2E%2e":   false,
		"https://remote.example/a/.%2e/b":   false,
		"https://remote.example/a/%2e":      false,
		"https://remote.example/inbox?":     false,
		"https://remote.example/x?q='a'":    false,
		"https://remote.example/x?q=\"a\"":  false,
		"https://remote.example/x?q=<a>":    false,
		"https://remote.example/x?q=a b":    false,
		"https://remote.example/x?q=日本":     false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			assert.False(t, want, raw)
			continue
		}
		assert.Equal(t, want, relaySendsURLAsIs(u), raw)
	}

	// url.Parse を通らない組み立て方。
	for name, u := range map[string]*url.URL{
		"relative path": {Scheme: "https", Host: "remote.example", Path: "inbox"},
		"empty host":    {Scheme: "https", Path: "/inbox"},
	} {
		assert.False(t, relaySendsURLAsIs(u), name)
	}
}

func TestRouteFailover_SendsURLsTheWorkerRewritesThroughTheProxy(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example:443/users/a/../b/inbox")
	assert.Equal(t, int32(0), w.hits.Load())
	assert.Equal(t, int32(1), a.hits.Load())

	_, err := postDelivery(t, c, "https://remote.example/users/b/inbox")
	require.NoError(t, err)
	assert.Equal(t, int32(1), w.hits.Load())
}

// 署名の無い要求は、Worker が URL の書き方を直しても困らないので中継へ渡す。
// Host の差し替えは、署名が無くても別のサーバーへの要求になるので渡さない。
func TestWorkersRelay_EligibleBySignature(t *testing.T) {
	w := newFakeRelay(t, "s1")
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, "http://proxy.example:8080"}, purposes: []Purpose{PurposeFetch}})
	for _, tc := range []struct {
		name, url, host, opaque string
		signed, want            bool
	}{
		{name: "signed", url: "https://remote.example/users/1", signed: true, want: true},
		{name: "signed and rewritten", url: "https://remote.example/a/../b", signed: true},
		{name: "unsigned and rewritten", url: "https://remote.example/a/../b", want: true},
		{name: "unsigned with another host", url: "https://remote.example/a", host: "other.example"},
		{name: "unsigned and opaque", url: "https://remote.example/a", opaque: "//remote.example/b"},
	} {
		req, err := http.NewRequestWithContext(WithPurpose(context.Background(), PurposeFetch), http.MethodGet, tc.url, nil)
		require.NoError(t, err)
		if tc.host != "" {
			req.Host = tc.host
		}
		req.URL.Opaque = tc.opaque
		if tc.signed {
			req.Header.Set("Signature", "x")
		}
		assert.Equal(t, tc.want, r.relay.eligible(req), tc.name)
	}
}

// signedRedirect answers /a with a redirect and records what the relay says
// about each request.
type signedRedirect struct {
	relay    *WorkersRelay
	eligible []bool
}

func (s *signedRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	s.eligible = append(s.eligible, s.relay.eligible(req))
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}
	if req.URL.Path == "/a" {
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", "https://other.example:443/b")
	}
	return resp, nil
}

// net/http はリダイレクトを追う要求にも Signature を写すので、行き先の URL にも
// 同じ検査が効く。
func TestWorkersRelay_ChecksTheURLOfASignedRedirect(t *testing.T) {
	r := newRelayRig(t, newFakeRelay(t, "s1"), relayRigOptions{entries: []string{RelayRouteName, "http://proxy.example:8080"}, purposes: []Purpose{PurposeFetch}})
	tr := &signedRedirect{relay: r.relay}
	req, err := http.NewRequestWithContext(WithPurpose(context.Background(), PurposeFetch), http.MethodGet, "https://remote.example/a", nil)
	require.NoError(t, err)
	req.Header.Set("Signature", "x")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, []bool{true, false}, tr.eligible)
}
