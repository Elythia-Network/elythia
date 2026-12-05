package safehttp

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func routeKey(route string, p Purpose, result string) RouteCountKey {
	return RouteCountKey{Route: route, Purpose: p, Result: result}
}

// 先頭のプロキシに届かず次のプロキシで送り直した要求は、先頭を「送り直し」、
// 次を「応答あり」と数える。宛先への要求としては用途と結果の数で 1 件のまま (#4358)。
func TestRequestCounter_CountsEachRouteOfAProxyFailover(t *testing.T) {
	a, b := newTestProxy(t, nil), newTestProxy(t, nil)
	r := newFailoverRig(t, nil, remoteLookup, a.srv.URL, b.srv.URL)
	r.net.setDown(a.addr(), true)
	counter := &RequestCounter{}
	c := &http.Client{Transport: TagPurpose(counter.Wrap(ProxyFailover(r.tr)), PurposeFetch), Timeout: 5 * time.Second}

	_, err := doGet(c, "http://remote.example/1")
	require.NoError(t, err)

	assert.Equal(t, map[RouteCountKey]uint64{
		routeKey(RouteNameProxy(a.addr()), PurposeFetch, RouteResultRetried):  1,
		routeKey(RouteNameProxy(b.addr()), PurposeFetch, RouteResultResponse): 1,
	}, counter.DrainRoutes())
	assert.Equal(t, uint64(1), counter.Snapshot().Get(PurposeFetch, ResultResponse))
	assert.Empty(t, counter.DrainRoutes(), "取り出したら空になる")
}

// 中継 Worker で届けた要求は中継と数える。Worker への接続に使う Transport も
// Proxy で経路を書くが、宛先への経路の数には入れない (#4358)。
func TestRequestCounter_CountsTheRelayOnceNotItsOwnTransport(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set(RelayHeaderOK, "ok")
		rw.WriteHeader(http.StatusAccepted)
	})
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	// Worker への Transport を、外向きの共通の形 (プロキシ無し = 直接と書く) にする。
	relayTr := NewSSRFSafeTransport([]string{"127.0.0.0/8"})
	t.Cleanup(relayTr.CloseIdleConnections)
	relay, err := NewWorkersRelay(WorkersRelayConfig{
		Endpoint: w.srv.URL, Secrets: []string{"s1"}, Purposes: []Purpose{PurposeDeliver},
		Transport: relayTr, Lookup: remoteLookup, Now: r.clock.Now,
	})
	require.NoError(t, err)
	counter := &RequestCounter{}
	c := &http.Client{Transport: TagPurpose(counter.Wrap(RouteFailover(r.tr, r.routes, relay)), PurposeDeliver), Timeout: 5 * time.Second}

	resp, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)
	assert.Equal(t, map[RouteCountKey]uint64{
		routeKey(RelayRouteName, PurposeDeliver, RouteResultResponse): 1,
	}, counter.DrainRoutes())
}

// 中継 Worker が宛先へ届けられなかったと返したら、中継を「送り直し」、次の
// プロキシを最後の経路として数える。
func TestRequestCounter_CountsTheRelayAsRetriedWhenItCouldNotDeliver(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(relayError(relayErrUnreachable, http.StatusBadGateway))
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	counter := &RequestCounter{}
	c := &http.Client{Transport: TagPurpose(counter.Wrap(RouteFailover(r.tr, r.routes, r.relay)), PurposeDeliver), Timeout: 5 * time.Second}

	_, _ = postDelivery(t, c, "https://remote.example/inbox")

	got := counter.DrainRoutes()
	assert.Equal(t, uint64(1), got[routeKey(RelayRouteName, PurposeDeliver, RouteResultRetried)])
	last := got[routeKey(RouteNameProxy(a.addr()), PurposeDeliver, RouteResultResponse)] +
		got[routeKey(RouteNameProxy(a.addr()), PurposeDeliver, RouteResultError)]
	assert.Equal(t, uint64(1), last, "最後の経路はプロキシ: %v", got)
	assert.Len(t, got, 2, "%v", got)
}

// プロキシの無い構成と、proxyBypassHosts の宛先は直接と数える。経路を選ぶ前に
// 断った要求 (宛先の検査) は「経路なし」のエラーと数える。
func TestRequestCounter_CountsDirectAndRefusedRequests(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)

	t.Run("no proxy", func(t *testing.T) {
		tr := NewSSRFSafeTransport([]string{"127.0.0.0/8"})
		t.Cleanup(tr.CloseIdleConnections)
		counter := &RequestCounter{}
		c := &http.Client{Transport: TagPurpose(counter.Wrap(tr), PurposeMedia)}
		code, err := doGet(c, target.URL)
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, code)
		code, err = doGet(c, target.URL)
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, code)
		assert.Equal(t, map[RouteCountKey]uint64{
			routeKey(RouteNameDirect, PurposeMedia, RouteResultResponse): 2,
		}, counter.DrainRoutes(), "使い回した接続も直接と数える")
	})

	t.Run("bypass host", func(t *testing.T) {
		a := newTestProxy(t, nil)
		tr := NewSSRFSafeTransport([]string{"127.0.0.0/8"}, WithProxies([]string{a.srv.URL}, []string{"127.0.0.1"}))
		t.Cleanup(tr.CloseIdleConnections)
		counter := &RequestCounter{}
		c := &http.Client{Transport: TagPurpose(counter.Wrap(tr), PurposeOther)}
		_, err := doGet(c, target.URL)
		require.NoError(t, err)
		assert.Equal(t, int32(0), a.hits.Load())
		assert.Equal(t, map[RouteCountKey]uint64{
			routeKey(RouteNameDirect, PurposeOther, RouteResultResponse): 1,
		}, counter.DrainRoutes())
	})

	t.Run("refused before a route", func(t *testing.T) {
		a := newTestProxy(t, nil)
		r := newFailoverRig(t, nil, remoteLookup, a.srv.URL)
		counter := &RequestCounter{}
		c := &http.Client{Transport: TagPurpose(counter.Wrap(r.tr), PurposeFetch), Timeout: 5 * time.Second}
		_, err := doGet(c, "http://internal.example/x")
		require.Error(t, err)
		assert.Equal(t, map[RouteCountKey]uint64{
			routeKey(RouteNameNone, PurposeFetch, RouteResultError): 1,
		}, counter.DrainRoutes())
	})
}

// 取り出した数を戻すと、次の取り出しに足される (Redis に書けなかったとき)。
func TestRequestCounter_RestoreRoutesAddsBack(t *testing.T) {
	counter := &RequestCounter{}
	counter.routes.add([]string{RouteNameDirect}, PurposeOther, false)
	m := counter.DrainRoutes()
	counter.routes.add([]string{RouteNameDirect}, PurposeOther, false)
	counter.RestoreRoutes(m)
	counter.RestoreRoutes(nil)
	assert.Equal(t, map[RouteCountKey]uint64{
		routeKey(RouteNameDirect, PurposeOther, RouteResultResponse): 2,
	}, counter.DrainRoutes())
}

// 経路の状態は試す順に並び、止まったプロキシは試し直す時刻と一緒に出る。中継 Worker
// は、管理者が止めたことと当日の上限に達したことも出す (#4358)。
func TestRoutes_StatusReportsEachRouteInOrder(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set(RelayHeaderOK, "ok")
		rw.WriteHeader(http.StatusAccepted)
	})
	r := newRelayRig(t, w, relayRigOptions{entries: []string{a.srv.URL, RelayRouteName}, limit: 1})
	r.net.setDown(a.addr(), true)
	c := r.client(PurposeDeliver)

	st := r.routes.Status(r.relay)
	require.Len(t, st, 2)
	assert.Equal(t, RouteStatus{Name: RouteNameProxy(a.addr())}, st[0])
	assert.Equal(t, RouteStatus{Name: RelayRouteName}, st[1])

	_, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	_, _ = postDelivery(t, c, "https://remote.example/inbox")

	st = r.routes.Status(r.relay)
	require.Len(t, st, 2)
	assert.True(t, st[0].Down)
	assert.Equal(t, r.clock.Now(), st[0].DownSince)
	assert.Equal(t, r.clock.Now().Add(proxyRetryAfter), st[0].RetryAt)
	assert.Equal(t, RelayRouteName, st[1].Name)
	assert.True(t, st[1].QuotaReached, "当日の上限 1 件を超えた")
	assert.False(t, st[1].Down)

	assert.Equal(t, []RouteStatus{{Name: RouteNameProxy(a.addr()), Down: true, DownSince: st[0].DownSince, RetryAt: st[0].RetryAt}},
		r.routes.Status(nil), "中継を作れなかったときはプロキシだけ")
}

// 管理者が中継 Worker を止めている間は、中継を飛ばして次の経路で送る。戻すと
// また中継を使う (#4358)。
func TestWorkersRelay_DisabledSkipsTheRelay(t *testing.T) {
	a := newTestProxy(t, nil)
	w := newFakeRelay(t, "s1")
	w.setReply(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set(RelayHeaderOK, "ok")
		rw.WriteHeader(http.StatusAccepted)
	})
	r := newRelayRig(t, w, relayRigOptions{entries: []string{RelayRouteName, a.srv.URL}})
	var disabled atomic.Bool
	disabled.Store(true)
	r.relay.isDisabled = disabled.Load
	c := r.client(PurposeDeliver)

	_, _ = postDelivery(t, c, "https://remote.example/inbox")
	assert.Equal(t, int32(0), w.hits.Load(), "止めている間は中継を使わない")
	assert.Equal(t, int32(1), a.hits.Load())
	assert.True(t, r.routes.Status(r.relay)[0].Disabled)

	disabled.Store(false)
	_, err := postDelivery(t, c, "https://remote.example/inbox")
	require.NoError(t, err)
	assert.Equal(t, int32(1), w.hits.Load(), "戻すと中継を使う")
	assert.False(t, r.routes.Status(r.relay)[0].Disabled)
}
