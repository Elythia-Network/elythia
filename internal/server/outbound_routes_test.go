package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/elythia-network/elythia/internal/testutil"
)

func newOutboundTestRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return mr, rdb
}

// countDirect counts one direct request of purpose on counter through a real
// transport, so that the test does not reach into safehttp's internals.
func countDirect(t *testing.T, counter *safehttp.RequestCounter, purpose safehttp.Purpose, n int) {
	t.Helper()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	tr := safehttp.NewSSRFSafeTransport([]string{"127.0.0.0/8"})
	t.Cleanup(tr.CloseIdleConnections)
	c := &http.Client{Transport: safehttp.TagPurpose(counter.Wrap(tr), purpose)}
	for range n {
		resp, err := c.Get(target.URL)
		require.NoError(t, err)
		_ = resp.Body.Close()
	}
}

// 経路ごとの件数は、その日の UTC の日付のハッシュへ足し、期限を付ける。Redis に
// 書けないときは数を捨てずに次に回し、戻ったら足す (#4358)。
func TestOutboundRouteCountStore_FlushAddsToTheDayHash(t *testing.T) {
	mr, rdb := newOutboundTestRedis(t)
	now := time.Date(2026, 12, 6, 23, 59, 0, 0, time.UTC)
	store := &outboundRouteCountStore{rdb: rdb, prefix: "mk:", now: func() time.Time { return now }}
	counter := &safehttp.RequestCounter{}
	ctx := context.Background()

	countDirect(t, counter, safehttp.PurposeDeliver, 2)
	store.flush(ctx, counter)
	countDirect(t, counter, safehttp.PurposeDeliver, 1)
	store.flush(ctx, counter)
	store.flush(ctx, counter) // 何も無いときは書かない

	key := "mk:outbound:count:2026-12-06"
	assert.Equal(t, "3", mr.HGet(key, "direct|deliver|response"))
	assert.Equal(t, outboundRouteCountTTL, mr.TTL(key))

	mr.SetError("down")
	countDirect(t, counter, safehttp.PurposeFetch, 1)
	store.flush(ctx, counter)
	mr.SetError("")
	now = now.Add(2 * time.Minute) // UTC の翌日
	store.flush(ctx, counter)
	assert.Equal(t, "1", mr.HGet("mk:outbound:count:2026-12-07", "direct|fetch|response"), "書けなかった数は次に足す")
	assert.Empty(t, mr.HGet(key, "direct|fetch|response"))
}

// Redis が無い構成では、止められるまで何もしない。
func TestOutboundRouteWorkers_DoNothingWithoutRedis(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 2)
	go func() {
		(&outboundRouteCountStore{now: time.Now}).run(ctx, &safehttp.RequestCounter{}, time.Millisecond)
		done <- struct{}{}
	}()
	go func() {
		(&outboundStatusPublisher{now: time.Now}).run(ctx, time.Millisecond)
		done <- struct{}{}
	}()
	time.Sleep(5 * time.Millisecond)
	cancel()
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("止められても返らない")
		}
	}
}

// 止めるときに、まだ足していない分を足す。
func TestOutboundRouteCountStore_RunFlushesOnStop(t *testing.T) {
	mr, rdb := newOutboundTestRedis(t)
	store := &outboundRouteCountStore{rdb: rdb, prefix: "", now: time.Now}
	counter := &safehttp.RequestCounter{}
	countDirect(t, counter, safehttp.PurposeOther, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		store.run(ctx, counter, time.Hour)
		close(done)
	}()
	cancel()
	<-done
	assert.Equal(t, "1", mr.HGet("outbound:count:"+outboundDay(time.Now()), "direct|other|response"))
}

// 各プロセスは経路の状態を自分の名前で書き、止めるときに消す。
func TestOutboundStatusPublisher_PublishesAndRemovesItsEntry(t *testing.T) {
	mr, rdb := newOutboundTestRedis(t)
	now := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
	retry := now.Add(30 * time.Second)
	p := &outboundStatusPublisher{
		rdb: rdb, prefix: "mk:", id: "host/1", role: "both", now: func() time.Time { return now },
		states: func() []outboundRouteStateJ {
			return []outboundRouteStateJ{{Name: "proxy:p.example:3128", Down: true, DownSince: &now, RetryAt: &retry}}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		p.run(ctx, time.Hour)
		close(done)
	}()
	// 値を書く命令と期限を付ける命令は、1回で送っても順に実行されるので、両方が揃うまで待つ。
	require.Eventually(t, func() bool {
		return mr.HGet("mk:outbound:routes", "host/1") != "" && mr.TTL("mk:outbound:routes") > 0
	}, 5*time.Second, time.Millisecond)
	var st outboundProcessState
	require.NoError(t, json.Unmarshal([]byte(mr.HGet("mk:outbound:routes", "host/1")), &st))
	assert.Equal(t, "both", st.Role)
	assert.True(t, st.UpdatedAt.Equal(now))
	require.Len(t, st.Routes, 1)
	assert.Equal(t, "proxy:p.example:3128", st.Routes[0].Name)
	assert.True(t, st.Routes[0].Down)
	assert.True(t, st.Routes[0].RetryAt.Equal(retry))

	cancel()
	<-done
	assert.Empty(t, mr.HGet("mk:outbound:routes", "host/1"), "止めるときに自分の行を消す")
}

// 管理画面の読み出しは、当日から 8 日分の件数を新しい日から、1 分以内に書いた
// プロセスの状態を名前の順に、中継の当日の件数と一緒に返す (#4358)。
func TestOutboundMonitor_ReadsCountsAndStates(t *testing.T) {
	mr, rdb := newOutboundTestRedis(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	mr.HSet("mk:outbound:count:2026-12-06", "workers|deliver|response", "5", "direct|fetch|error", "2", "broken", "1", "proxy:p.example:3128|media|retried", "x")
	mr.HSet("mk:outbound:count:2026-11-29", "direct|other|response", "7")
	mr.HSet("mk:outbound:count:2026-11-28", "direct|other|response", "9") // 8 日より前は読まない
	require.NoError(t, mr.Set("mk:workersRelay:count:2026-12-06", "5"))
	fresh, _ := json.Marshal(outboundProcessState{Role: "queue", UpdatedAt: now.Add(-10 * time.Second), Routes: []outboundRouteStateJ{{Name: "workers", Disabled: true}}})
	fresh2, _ := json.Marshal(outboundProcessState{Role: "server", UpdatedAt: now, Routes: []outboundRouteStateJ{}})
	stale, _ := json.Marshal(outboundProcessState{Role: "both", UpdatedAt: now.Add(-2 * time.Minute)})
	gone, _ := json.Marshal(outboundProcessState{Role: "both", UpdatedAt: now.Add(-11 * time.Minute)})
	mr.HSet("mk:outbound:routes", "b/2", string(fresh), "a/1", string(fresh2), "old/3", string(stale), "bad/4", "{", "dead/5", string(gone))

	m := &outboundMonitor{rdb: rdb, prefix: "mk:", relay: true, dailyLimit: 90000,
		purposes: []string{"deliver", "fetch"}, preferFor: []string{"deliver"}, now: func() time.Time { return now }}
	got, err := m.OutboundStatus(context.Background())
	require.NoError(t, err)

	assert.Equal(t, apiadmin.OutboundRelayStatus{Configured: true, DailyLimit: 90000, TodayCount: 5,
		Purposes: []string{"deliver", "fetch"}, PreferFor: []string{"deliver"}}, got.Relay)
	require.Len(t, got.Days, outboundRouteCountDays)
	assert.Equal(t, "2026-12-06", got.Days[0].Date)
	assert.Equal(t, "2026-11-29", got.Days[7].Date)
	assert.Equal(t, []apiadmin.OutboundCount{
		{Route: "direct", Purpose: "fetch", Result: "error", Count: 2},
		{Route: "workers", Purpose: "deliver", Result: "response", Count: 5},
	}, got.Days[0].Counts, "読めない行は飛ばし、経路・用途・結果の順に並べる")
	assert.Equal(t, []apiadmin.OutboundCount{{Route: "direct", Purpose: "other", Result: "response", Count: 7}}, got.Days[7].Counts)
	assert.Empty(t, got.Days[1].Counts)
	assert.NotNil(t, got.Days[1].Counts)

	require.Len(t, got.Processes, 2, "1 分より古い行と読めない行は返さない")
	assert.Empty(t, mr.HGet("mk:outbound:routes", "bad/4"), "読めない行は消す")
	assert.Empty(t, mr.HGet("mk:outbound:routes", "dead/5"), "10 分より古い行は消す (異常終了したプロセス)")
	assert.NotEmpty(t, mr.HGet("mk:outbound:routes", "old/3"), "2 分前の行は出さないが、時計のずれを考えて消さない")
	assert.Equal(t, "a/1", got.Processes[0].ID)
	assert.Equal(t, "server", got.Processes[0].Role)
	assert.Equal(t, "b/2", got.Processes[1].ID)
	assert.Equal(t, []apiadmin.OutboundRouteStatus{{Name: "workers", Disabled: true}}, got.Processes[1].Routes)

	// 中継を使う構成でも、UTC の 0 時から最初の中継の要求までは当日のキーが無い。
	// そのときも失敗にせず、0 件と返す。
	mr.Del("mk:workersRelay:count:2026-12-06")
	got, err = m.OutboundStatus(context.Background())
	require.NoError(t, err)
	assert.Zero(t, got.Relay.TodayCount)
	assert.Len(t, got.Processes, 2)

	m.relay = false
	got, err = m.OutboundStatus(context.Background())
	require.NoError(t, err)
	assert.Zero(t, got.Relay.TodayCount, "中継を使わない構成では数を読まない")
	assert.Empty(t, got.Relay.Purposes, "中継を使わない構成では用途を返さない")
	assert.Empty(t, got.Relay.PreferFor)

	mr.SetError("down")
	_, err = m.OutboundStatus(context.Background())
	require.Error(t, err)
}

// 中継を管理者が止めたかは、キャッシュ付きの meta から読み、写しを持つ。写しが
// 古くなったら裏で読み直す。読めないときは前の値のまま (最初は止めない) (#4358)。
func TestServer_WorkersRelayDisabledReadsMeta(t *testing.T) {
	assert.False(t, (&Server{}).workersRelayDisabled(), "meta が入る前は止めない")

	repo := testutil.NewMockMetaRepository()
	repo.Meta = &model.Meta{ID: "x", WorkersRelayDisabled: true}
	s := &Server{outboundMeta: repository.NewCachedMetaRepositoryWithTTL(repo, 0)}
	assert.True(t, s.workersRelayDisabled(), "最初は待って読む")

	repo.Meta.WorkersRelayDisabled = false
	assert.True(t, s.workersRelayDisabled(), "新しいうちは写しを返し、meta を読まない")
	calls := repo.FetchCalls
	s.outboundRelayDisabled.loadedAt.Store(relayDisabledNow() - int64(2*relayDisabledRefresh))
	_ = s.workersRelayDisabled()
	require.Eventually(t, func() bool { return !s.workersRelayDisabled() }, 5*time.Second, time.Millisecond, "古くなったら読み直す")
	// 裏の読み直しが終わるのを待ってから数を読む (#4446)。Eventually の条件の中でも読み
	// 直しが起きうるので、値が変わっただけでは、モックの数を書く goroutine が終わった
	// とは限らない。refreshing は読み直しの最後に atomic で下ろすので、false を読めば
	// それまでの書き込みが見える。
	require.Eventually(t, func() bool { return !s.outboundRelayDisabled.refreshing.Load() }, 5*time.Second, time.Millisecond)
	assert.Greater(t, repo.FetchCalls, calls)

	failing := testutil.NewMockMetaRepository()
	failing.FetchErr = errors.New("db down")
	s = &Server{outboundMeta: repository.NewCachedMetaRepositoryWithTTL(failing, 0)}
	assert.False(t, s.workersRelayDisabled(), "読めないときは中継を使い続ける")
	assert.NotZero(t, s.outboundRelayDisabled.loadedAt.Load(), "読めなくても次の読み直しまで待つ (要求ごとに DB を引かない)")
}

// プロキシがあれば、中継 Worker を使わない構成でも経路の並びを作り、経路の状態を
// 出す。プロキシが無ければ作らない (全部直接) (#4358)。
func TestOutboundRouteStates_WithAndWithoutProxies(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	proxyAddr := ln.Addr().String()
	require.NoError(t, ln.Close())

	s := &Server{config: &config.Config{Proxies: []string{"http://user:pass@" + proxyAddr}}}
	routes := s.outboundRoutes()
	require.NotNil(t, routes)
	assert.False(t, routes.HasRelay())
	assert.Nil(t, s.outboundRelay(), "中継を使わない構成では作らない")
	assert.Equal(t, []outboundRouteStateJ{{Name: "proxy:" + proxyAddr}}, s.outboundRouteStates(), "認証情報は名前に入らない")
	// 中継を使わない構成で、プロキシが 1 つなら送り直しを重ねない (今までどおり)。
	_, isTransport := s.withProxyFailover(s.outboundTransport()).(*http.Transport)
	assert.True(t, isTransport)

	direct := &Server{config: &config.Config{}}
	assert.Nil(t, direct.outboundRoutes())
	assert.Equal(t, []outboundRouteStateJ{}, direct.outboundRouteStates())
}

// 中継 Worker を使う構成では、中継の状態も試す順に出し、管理者が止めたことを
// 反映する。
func TestOutboundRouteStates_IncludesTheRelay(t *testing.T) {
	_, rdb := newOutboundTestRedis(t)
	repo := testutil.NewMockMetaRepository()
	repo.Meta = &model.Meta{ID: "x", WorkersRelayDisabled: true}
	s := &Server{
		config: &config.Config{
			Proxies: []string{config.RelayRouteName, "http://127.0.0.1:1"},
			WorkersRelay: config.WorkersRelayOptions{
				Endpoint: "https://relay.example", Secrets: []string{"s"}, Purposes: []string{"deliver"}, DailyLimit: 10,
			},
		},
		redis:        &cache.RedisClients{Default: rdb},
		outboundMeta: repository.NewCachedMetaRepositoryWithTTL(repo, time.Minute),
	}
	assert.Equal(t, []outboundRouteStateJ{
		{Name: safehttp.RelayRouteName, Disabled: true},
		{Name: "proxy:127.0.0.1:1"},
	}, s.outboundRouteStates())
}

// 管理画面の読み手は、中継の用途と中継を先に使う用途を設定から受け取る (#4413)。
func TestServer_NewOutboundMonitorReadsTheRelayConfig(t *testing.T) {
	_, rdb := newOutboundTestRedis(t)
	s := &Server{
		config: &config.Config{
			Proxies: []string{"http://127.0.0.1:1", config.RelayRouteName},
			Redis:   config.RedisOptions{Prefix: "mk"},
			WorkersRelay: config.WorkersRelayOptions{
				Endpoint: "https://relay.example", Secrets: []string{"s"}, DailyLimit: 10,
				Purposes: []string{"deliver", "fetch"}, PreferFor: []string{"deliver"},
			},
		},
		redis: &cache.RedisClients{Default: rdb},
	}
	m := s.newOutboundMonitor()
	assert.True(t, m.relay)
	assert.Equal(t, "mk:", m.prefix)
	assert.Equal(t, int64(10), m.dailyLimit)
	assert.Equal(t, []string{"deliver", "fetch"}, m.purposes)
	assert.Equal(t, []string{"deliver"}, m.preferFor)
	assert.NotNil(t, m.now)
}
