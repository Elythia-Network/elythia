package relayhealth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/relay"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newTestStore(t *testing.T) (*Store, *miniredis.Miniredis, *clock) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	c := &clock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	s := NewStore(rdb, "p:")
	s.SetClockForTest(c.Now)
	return s, mr, c
}

func accepted(id string) *model.Relay {
	return &model.Relay{ID: id, Inbox: "https://" + id + ".example/inbox", Status: relay.StatusAccepted}
}

// 受信はメモリで数え、停止の最後の書き込みで Redis へ足す。リレー x 種別で
// 日ごとに数え、最後に受け取った時刻を残す (#3059)。
func TestService_RecordsAndFlushes(t *testing.T) {
	s, _, c := newTestStore(t)
	svc := NewService(s, time.Hour)
	svc.SetClockForTest(c.Now)
	svc.Start(context.Background())
	svc.RecordReceipt("r1", "Announce")
	svc.RecordReceipt("r1", "Announce")
	svc.RecordReceipt("r1", "Create/Note")
	svc.RecordReceipt("", "Announce")
	var nilSvc *Service
	nilSvc.RecordReceipt("r1", "Announce")
	svc.Stop(context.Background())

	report, err := s.Statuses(context.Background(), []*model.Relay{accepted("r1"), accepted("r2")})
	require.NoError(t, err)
	require.NotNil(t, report.TrackingSince, "数え始めた時刻を残す")
	require.Len(t, report.Relays, 2)
	r1 := report.Relays[0]
	require.NotNil(t, r1.LastReceivedAt)
	assert.True(t, r1.LastReceivedAt.Equal(c.now))
	require.Len(t, r1.Days, Days)
	assert.Equal(t, "2026-12-06", r1.Days[0].Date)
	assert.Equal(t, []KindCount{{Kind: "Announce", Count: 2}, {Kind: "Create/Note", Count: 1}}, r1.Days[0].Counts)
	assert.Empty(t, r1.Days[1].Counts)
	assert.NotNil(t, r1.Days[1].Counts, "空でも nil にしない")
	assert.Nil(t, report.Relays[1].LastReceivedAt)
}

// 1 回の書き込みまでに持つ組み合わせには上限がある。超えた分は捨てて数を残す。
func TestService_CellsAreCapped(t *testing.T) {
	s, _, _ := newTestStore(t)
	svc := NewService(s, time.Hour)
	for i := 0; i < maxCells; i++ {
		svc.RecordReceipt("r1", fmt.Sprintf("K%d", i))
	}
	svc.RecordReceipt("r1", "Over")
	svc.RecordReceipt("r1", "K0")
	counts, last, dropped := svc.drain()
	assert.Len(t, counts, maxCells)
	assert.Equal(t, int64(2), counts[cell{relay: "r1", kind: "K0"}])
	assert.Equal(t, int64(1), dropped)
	assert.Contains(t, last, "r1", "捨てた回も最後に受け取った時刻は進める")
	svc.flush(context.Background())
	_, _, dropped = svc.drain()
	assert.Zero(t, dropped, "取り出したら戻る")
}

// 止まったかは、最後に受け取った時刻・承認された時刻・数え始めた時刻のうち
// 最も新しいものから StaleAfter を過ぎたかで決める。accepted でないリレーと、
// 数え始めていないときは判定しない。
func TestStale(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	day := 24 * time.Hour
	cases := map[string]struct {
		r                          *model.Relay
		last, acceptedAt, tracking *time.Time
		want                       bool
	}{
		"received recently":         {accepted("r"), ago(day), nil, ago(30 * day), false},
		"received long ago":         {accepted("r"), ago(8 * day), nil, ago(30 * day), true},
		"just past the threshold":   {accepted("r"), ago(StaleAfter + time.Second), nil, nil, true},
		"exactly the threshold":     {accepted("r"), ago(StaleAfter), nil, nil, false},
		"never received, tracked":   {accepted("r"), nil, nil, ago(8 * day), true},
		"never received, new track": {accepted("r"), nil, nil, ago(day), false},
		"accepted recently":         {accepted("r"), nil, ago(day), ago(30 * day), false},
		"accepted after last":       {accepted("r"), ago(20 * day), ago(2 * day), ago(30 * day), false},
		"not tracking yet":          {accepted("r"), nil, nil, nil, false},
		"requesting":                {&model.Relay{ID: "r", Status: relay.StatusRequesting}, nil, nil, ago(30 * day), false},
		"nil relay":                 {nil, nil, nil, ago(30 * day), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, stale(tc.r, tc.last, tc.acceptedAt, tc.tracking, now))
		})
	}
}

// 承認された時刻と数え始めた時刻を残す。数え始めた時刻は最初の 1 回だけ。
// 読めない行・捨てた数・期限も扱う。
func TestStore_StatusesReadsEverything(t *testing.T) {
	s, mr, c := newTestStore(t)
	ctx := context.Background()
	first := c.now
	require.NoError(t, s.MarkTrackingStarted(ctx))
	c.now = first.Add(48 * time.Hour)
	require.NoError(t, s.MarkTrackingStarted(ctx))
	require.NoError(t, s.MarkAccepted(ctx, "r1"))
	require.NoError(t, s.Flush(ctx, map[cell]int64{{relay: "r1", kind: "Announce"}: 3, {relay: "r1", kind: "Zero"}: 0}, map[string]time.Time{"r1": c.now}, 2))
	mr.HSet("p:relay:recv:2026-12-08", "bad", "1", "r1|Announce2", "x", "|Announce", "1")
	mr.HSet("p:relay:recv:2026-12-07", "dropped", "x")

	report, err := s.Statuses(ctx, []*model.Relay{accepted("r1")})
	require.NoError(t, err)
	require.NotNil(t, report.TrackingSince)
	assert.True(t, report.TrackingSince.Equal(first), "数え始めた時刻は最初の 1 回だけ")
	assert.Equal(t, int64(2), report.Dropped)
	st := report.Relays[0]
	require.NotNil(t, st.AcceptedAt)
	assert.True(t, st.AcceptedAt.Equal(c.now))
	assert.Equal(t, []KindCount{{Kind: "Announce", Count: 3}}, st.Days[0].Counts)
	assert.Equal(t, dayTTL, mr.TTL("p:relay:recv:2026-12-08"))
	assert.Equal(t, 9*24*time.Hour, dayTTL)
	assert.False(t, st.Stale)

	c.now = c.now.Add(StaleAfter + time.Hour)
	report, err = s.Statuses(ctx, []*model.Relay{accepted("r1")})
	require.NoError(t, err)
	assert.True(t, report.Relays[0].Stale)
	assert.Empty(t, report.Relays[0].Days[0].Counts, "今日 (7 日後) にはまだ何も無い")
}

// 数え始める前 (trackingSince のキーが無い) も読める。
func TestStore_StatusesBeforeTracking(t *testing.T) {
	s, _, _ := newTestStore(t)
	report, err := s.Statuses(context.Background(), []*model.Relay{accepted("r1")})
	require.NoError(t, err)
	assert.Nil(t, report.TrackingSince)
	assert.False(t, report.Relays[0].Stale)
}

// 1 日のハッシュの行が上限に達したら、新しい行の数は書かずに dropped へ回す。
// 既にある行には足し続け、最後に受け取った時刻も書く。
func TestStore_DayFieldCap(t *testing.T) {
	s, mr, c := newTestStore(t)
	ctx := context.Background()
	key := "p:relay:recv:2026-12-06"
	for i := 0; i < maxFieldsPerDay-1; i++ {
		mr.HSet(key, fmt.Sprintf("r1|K%d", i), "1")
	}
	require.NoError(t, s.Flush(ctx, map[cell]int64{{relay: "r1", kind: "Last"}: 1}, nil, 0))
	assert.Equal(t, "1", mr.HGet(key, "r1|Last"), "上限の 1 つ手前なので書く")
	require.NoError(t, s.Flush(ctx, map[cell]int64{{relay: "r1", kind: "Over"}: 2, {relay: "r1", kind: "Last"}: 4}, map[string]time.Time{"r1": c.now}, 1))
	assert.Empty(t, mr.HGet(key, "r1|Over"))
	assert.Equal(t, "5", mr.HGet(key, "r1|Last"), "既にある行には足し続ける")
	assert.Equal(t, "3", mr.HGet(key, droppedField))
	assert.NotEmpty(t, mr.HGet("p:relay:lastReceived", "r1"), "最後に受け取った時刻は書く")
}

// Redis が無い構成は何もしない。読めないときはエラーを返す。
func TestStore_NilAndErrors(t *testing.T) {
	assert.Nil(t, NewStore(nil, "p:"))
	var s *Store
	ctx := context.Background()
	require.NoError(t, s.MarkTrackingStarted(ctx))
	require.NoError(t, s.MarkAccepted(ctx, "r1"))
	require.NoError(t, s.Flush(ctx, nil, nil, 0))
	report, err := s.Statuses(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, report.Relays)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = rdb.Close() })
	broken := NewStore(rdb, "p:")
	// 閉じるとポートを手放し、並行する別のテストの miniredis が拾うとつながってしまう
	// (#4446)。ポートを持ったまま、接続を切る。
	testutil.MiniredisDown(mr)
	_, err = broken.Statuses(ctx, []*model.Relay{accepted("r1")})
	require.Error(t, err)
	require.Error(t, broken.Flush(ctx, map[cell]int64{{relay: "r1", kind: "A"}: 1}, nil, 0))

	// 書けなくても停止は止まらない (警告だけ)。
	svc := NewService(broken, time.Hour)
	svc.Start(ctx)
	svc.RecordReceipt("r1", "Announce")
	svc.Stop(ctx)
	svc.Stop(ctx)
}

// ReportFor は一覧を読み、受信を重ねる。一覧を読めなければエラー。
func TestReportFor(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	report, err := ReportFor(func(context.Context) ([]*model.Relay, error) { return []*model.Relay{accepted("r1")}, nil }, s)(ctx)
	require.NoError(t, err)
	require.Len(t, report.Relays, 1)
	_, err = ReportFor(func(context.Context) ([]*model.Relay, error) { return nil, errors.New("db down") }, s)(ctx)
	require.ErrorContains(t, err, "db down")
}

// 周期が来れば自動で書く。
func TestService_PeriodicFlush(t *testing.T) {
	s, mr, _ := newTestStore(t)
	svc := NewService(s, 10*time.Millisecond)
	svc.Start(context.Background())
	t.Cleanup(func() { svc.Stop(context.Background()) })
	svc.Start(context.Background())
	svc.RecordReceipt("r1", "Announce")
	require.Eventually(t, func() bool { return mr.HGet("p:relay:lastReceived", "r1") != "" }, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, DefaultFlushInterval, NewService(nil, 0).interval)
}
