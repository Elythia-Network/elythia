package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/safehttp"
)

// outboundTestServer returns a Server whose outbound clients may reach
// loopback, and a remote that answers every request with 200 and an empty
// ActivityPub object.
func outboundTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", activitypub.MimeType)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(remote.Close)
	s := &Server{config: &config.Config{AllowedPrivateNetworks: []string{"127.0.0.1/32"}}}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })
	return s, remote
}

// getOK sends a GET to url with c and requires a response.
func getOK(t *testing.T, c *http.Client, url string) {
	t.Helper()
	resp, err := c.Get(url)
	drain(t, resp, err)
}

func drain(t *testing.T, resp *http.Response, err error) {
	t.Helper()
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	require.NoError(t, resp.Body.Close())
}

// 配送と取得は別の client で送り、別々に数える (#4303)。AP の client の
// メソッドは ctx を取らないので、client を分けないと用途を分けられない。
func TestAPClients_CountDeliveriesApartFromFetches(t *testing.T) {
	s, remote := outboundTestServer(t)
	fetch, deliver := s.apClients()

	_, err := fetch.FetchUnsigned(remote.URL + "/actor")
	require.NoError(t, err)
	priv, _, err := activitypub.GenerateEd25519Keypair()
	require.NoError(t, err)
	key, err := activitypub.NewEd25519PrivateKey("https://local.example/users/a#ed25519-key", priv)
	require.NoError(t, err)
	body := []byte(`{"type":"Create"}`)
	for range 2 {
		resp, err := deliver.PostSignedDigest(remote.URL+"/inbox", body, activitypub.SHA256Digest(body), key)
		drain(t, resp, err)
	}

	snap := s.outboundRequestCounter().Snapshot()
	assert.EqualValues(t, 1, snap.Get(safehttp.PurposeFetch, safehttp.ResultResponse))
	assert.EqualValues(t, 2, snap.Get(safehttp.PurposeDeliver, safehttp.ResultResponse))
	assert.EqualValues(t, 0, snap.Get(safehttp.PurposeOther, safehttp.ResultResponse))
}

// どの作り手の client も、同じ数える層を通る。共有の Transport を使う client、
// 共有の Transport を渡す経路 (media proxy など)、Transport を別に持つ client
// (プラグイン、疎通の診断) のどれも (#4303)。
func TestOutboundClients_CountByPurpose(t *testing.T) {
	s, remote := outboundTestServer(t)
	dead := "http://" + closedAddr(t) + "/"

	getOK(t, s.outboundClient(safehttp.PurposeMedia, 5*time.Second), remote.URL)
	getOK(t, (&http.Client{Transport: s.outboundRoundTripperFor(safehttp.PurposeMedia)}), remote.URL)
	getOK(t, (&http.Client{Transport: s.outboundRoundTripperFor(safehttp.Purpose("upload"))}), remote.URL)
	getOK(t, s.isolatedOutboundClient(5*time.Second), remote.URL)
	getOK(t, s.diagnosticOutboundClient(5*time.Second), remote.URL)
	_, err := s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get(dead)
	require.Error(t, err)

	snap := s.outboundRequestCounter().Snapshot()
	assert.EqualValues(t, 2, snap.Get(safehttp.PurposeMedia, safehttp.ResultResponse))
	assert.EqualValues(t, 3, snap.Get(safehttp.PurposeOther, safehttp.ResultResponse),
		"the plugin and diagnosis clients, and an unknown purpose, are other")
	assert.EqualValues(t, 1, snap.Get(safehttp.PurposeFetch, safehttp.ResultError), "a failure to connect is an error")
	assert.EqualValues(t, 0, snap.Get(safehttp.PurposeFetch, safehttp.ResultResponse))
}

// プロキシを替えて送り直しても、宛先への要求としては 1 件に数える (#4303)。
func TestOutboundClients_CountAFailedOverRequestOnce(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(live.Close)
	s := &Server{config: &config.Config{Proxies: []string{"http://" + closedAddr(t), live.URL}}}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })

	getOK(t, s.outboundClient(safehttp.PurposeFetch, 5*time.Second), "http://93.184.215.14/")

	snap := s.outboundRequestCounter().Snapshot()
	assert.EqualValues(t, 1, snap.Get(safehttp.PurposeFetch, safehttp.ResultResponse))
	assert.EqualValues(t, 0, snap.Get(safehttp.PurposeFetch, safehttp.ResultError))
}

// /metrics に mk_outbound_requests_total を出す (#4303)。
func TestBuildMetricsHandler_ExposesOutboundRequests(t *testing.T) {
	s, remote := outboundTestServer(t)
	getOK(t, s.outboundClient(safehttp.PurposeMedia, 5*time.Second), remote.URL)
	_, err := s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get("http://" + closedAddr(t) + "/")
	require.Error(t, err)

	handler, err := buildMetricsHandler(newQueueMetrics(newFakeMetricsDriver(map[string]int{}, map[string]int{})), newOutboundRequestCollector(s.outboundRequestCounter()))
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	out := rec.Body.String()
	assert.Contains(t, out, `mk_outbound_requests_total{purpose="media",result="response"} 1`)
	assert.Contains(t, out, `mk_outbound_requests_total{purpose="media",result="error"} 0`)
	assert.Contains(t, out, `mk_outbound_requests_total{purpose="fetch",result="error"} 1`)
	assert.Contains(t, out, `mk_outbound_requests_total{purpose="fetch",result="response"} 0`)
	assert.Equal(t, len(safehttp.Purposes)*len(safehttp.Results), strings.Count(out, "\nmk_outbound_requests_total{"),
		"every purpose and result is exposed, even at zero")
}

// outboundLogLines returns the outbound request lines of logs.
func outboundLogLines(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs), "\n") {
		if !strings.Contains(l, "outbound: requests by purpose") {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(l), &m))
		lines = append(lines, m)
	}
	return lines
}

// 1 時間ごとの行は、その間の件数を用途ごとに出す。要求の無い間は出さず、止める
// ときは最後の行の後の件数を出す (#4303)。
func TestOutboundRequestLog(t *testing.T) {
	logs := captureSlog(t)
	s, remote := outboundTestServer(t)
	client := s.outboundClient(safehttp.PurposeDeliver, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	const interval = 50 * time.Millisecond

	getOK(t, client, remote.URL)
	_, err := s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get("http://" + closedAddr(t) + "/")
	require.Error(t, err)
	// 件数を積んだ後に始めるので、始める前の件数は数えない。
	l := newOutboundRequestLog(s.outboundRequestCounter())
	go func() {
		defer close(done)
		l.run(ctx, interval)
	}()
	getOK(t, client, remote.URL)
	require.Eventually(t, func() bool { return len(outboundLogLines(t, logs.String())) == 1 }, 5*time.Second, 10*time.Millisecond)
	// 何も送らない間は、行を出さない。
	time.Sleep(3 * interval)
	require.Len(t, outboundLogLines(t, logs.String()), 1)

	getOK(t, s.outboundClient(safehttp.PurposeMedia, 5*time.Second), remote.URL)
	_, err = s.outboundClient(safehttp.PurposeMedia, 5*time.Second).Get("http://" + closedAddr(t) + "/")
	require.Error(t, err)
	// 次の tick より前に止めても、端数を出す。
	cancel()
	<-done

	lines := outboundLogLines(t, logs.String())
	require.GreaterOrEqual(t, len(lines), 2)
	first := lines[0]
	assert.EqualValues(t, 1, first["deliver"])
	assert.EqualValues(t, 0, first["deliver_errors"])
	assert.EqualValues(t, 0, first["fetch"], "the requests before the start are not counted")
	assert.EqualValues(t, 0, first["fetch_errors"])
	assert.Equal(t, "INFO", first["level"])
	assert.NotEmpty(t, first["window"])
	var media, mediaErrors, deliver float64
	for _, l := range lines[1:] {
		media += l["media"].(float64)
		mediaErrors += l["media_errors"].(float64)
		deliver += l["deliver"].(float64)
	}
	assert.EqualValues(t, 2, media, "the requests after the last line are logged on stop")
	assert.EqualValues(t, 1, mediaErrors)
	assert.EqualValues(t, 0, deliver)
}
