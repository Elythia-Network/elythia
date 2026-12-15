package deliveryhealth

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/testutil"
)

// 成功は種別 x 分類の全体にだけ、失敗は全体とホストごとの両方に数える。種別の
// 無い結果 (受信側) は数えない (#3060)。
func TestAggregator_CountsKinds(t *testing.T) {
	a := NewAggregator(0)
	a.Record("a.example", Outcome{Class: ClassSuccess, Kind: "Create/Note"})
	a.Record("a.example", Outcome{Class: ClassSuccess, Kind: "Create/Note"})
	a.Record("b.example", Outcome{Class: ClassClientError, Status: 400, Kind: "Update/Note"})
	a.Record("b.example", Outcome{Class: ClassClientError, Status: 400})

	assert.Equal(t, map[KindKey]int64{
		{Kind: "Create/Note", Class: ClassSuccess}:                        2,
		{Kind: "Update/Note", Class: ClassClientError}:                    1,
		{Host: "b.example", Kind: "Update/Note", Class: ClassClientError}: 1,
	}, drainKinds(t, a, 0))
	assert.Empty(t, drainKinds(t, a, 0), "取り出したら空になる")
}

// 受信側の成功の判定 (SetSucceeded) を使うと、そちらの判定でホストごとに数える。
func TestAggregator_KindFailuresFollowTheSuccessPredicate(t *testing.T) {
	a := NewAggregator(0)
	a.SetSucceeded(func(c OutcomeClass) bool { return c == ClassSuccess || c == ClassGone })
	a.Record("a.example", Outcome{Class: ClassGone, Kind: "Delete"})
	assert.Equal(t, map[KindKey]int64{{Kind: "Delete", Class: ClassGone}: 1}, drainKinds(t, a, 0))
}

// 1 回の書き込みまでに持つ相手ごとの行には上限がある。超えた分は内訳から捨てて
// 数を残し、既にある行と全体の行は数え続ける。上限は取り出すたびに戻る。
func TestAggregator_KindCellsAreCapped(t *testing.T) {
	a := NewAggregator(0)
	for i := 0; i < maxKindCells; i++ {
		a.Record(fmt.Sprintf("h%d.example", i), Outcome{Class: ClassTransport, Kind: "Create/Note"})
	}
	a.Record("over.example", Outcome{Class: ClassTransport, Kind: "Create/Note"})
	a.Record("h0.example", Outcome{Class: ClassTransport, Kind: "Create/Note"})
	// 上限の後に初めて出た種別も、全体には数える。
	a.Record("over.example", Outcome{Class: ClassSuccess, Kind: "Delete"})

	got := drainKinds(t, a, 1)
	assert.Len(t, got, maxKindCells+2, "相手ごとの行 maxKindCells と全体の 2 行")
	assert.Equal(t, int64(maxKindCells+2), got[KindKey{Kind: "Create/Note", Class: ClassTransport}])
	assert.Equal(t, int64(1), got[KindKey{Kind: "Delete", Class: ClassSuccess}])
	assert.Equal(t, int64(2), got[KindKey{Host: "h0.example", Kind: "Create/Note", Class: ClassTransport}])
	assert.NotContains(t, got, KindKey{Host: "over.example", Kind: "Create/Note", Class: ClassTransport})
	_ = drainKinds(t, a, 0)

	a.Record("over.example", Outcome{Class: ClassTransport, Kind: "Create/Note"})
	assert.Contains(t, drainKinds(t, a, 0), KindKey{Host: "over.example", Kind: "Create/Note", Class: ClassTransport}, "取り出した後は上限が戻る")
}

// 1 日のハッシュの行が上限に達したら、相手ごとの行は書かずに dropped へ回す。
// 全体の行は書き続ける。
func TestStore_KindsDayFieldCap(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s.SetClockForTest(func() time.Time { return now })
	key := "apDeliveryHealth:kind:2026-12-06"
	for i := 0; i < maxKindFieldsPerDay-1; i++ {
		mr.HSet(key, fmt.Sprintf("h%d.example|Create/Note|transport", i), "1")
	}
	// 上限の 1 つ手前なので、まだ書く。
	require.NoError(t, s.FlushKinds(ctx, map[KindKey]int64{{Host: "a.example", Kind: "Delete", Class: ClassGone}: 1}, 0))
	require.NoError(t, s.FlushKinds(ctx, map[KindKey]int64{
		{Host: "b.example", Kind: "Delete", Class: ClassGone}: 2,
		{Kind: "Delete", Class: ClassGone}:                    5,
	}, 1))

	assert.Equal(t, "1", mr.HGet(key, "a.example|Delete|gone"))
	assert.Empty(t, mr.HGet(key, "b.example|Delete|gone"))
	assert.Equal(t, "5", mr.HGet(key, "|Delete|gone"))
	assert.Equal(t, "3", mr.HGet(key, kindDroppedField))
}

// 1 日に返す失敗の行は MaxFailuresPerDay まで (多い順)。返さなかった行の数を残す。
func TestStore_QueryKindsTruncatesFailures(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	m := map[KindKey]int64{}
	for i := 0; i < MaxFailuresPerDay+2; i++ {
		m[KindKey{Host: fmt.Sprintf("h%04d.example", i), Kind: "Create/Note", Class: ClassTransport}] = 1
	}
	m[KindKey{Host: "top.example", Kind: "Create/Note", Class: ClassTransport}] = 9
	require.NoError(t, s.FlushKinds(ctx, m, 0))

	days, err := s.QueryKinds(ctx)
	require.NoError(t, err)
	require.Len(t, days[0].Failures, MaxFailuresPerDay)
	assert.Equal(t, "top.example", days[0].Failures[0].Host)
	assert.Equal(t, 3, days[0].OmittedFailures)
	assert.Zero(t, days[1].OmittedFailures)
}

func drainKinds(t *testing.T, a *Aggregator, wantDropped int64) map[KindKey]int64 {
	t.Helper()
	m, dropped := a.DrainKinds()
	assert.Equal(t, wantDropped, dropped, "dropped since the previous drain")
	return m
}

// 日ごとのハッシュに足し、当日から過去 7 日を新しい順に読む。全体と失敗を分け、
// 失敗は多い順に並べる。期限は読む日より 1 日長い。
func TestStore_FlushAndQueryKinds(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 0, 30, 0, 0, time.UTC)
	s.SetClockForTest(func() time.Time { return now.Add(-24 * time.Hour) })
	require.NoError(t, s.FlushKinds(ctx, map[KindKey]int64{
		{Kind: "Create/Note", Class: ClassSuccess}: 5,
	}, 0))
	s.SetClockForTest(func() time.Time { return now })
	require.NoError(t, s.FlushKinds(ctx, map[KindKey]int64{
		{Kind: "Update/Note", Class: ClassSuccess}:                        3,
		{Kind: "Update/Note", Class: ClassClientError}:                    3,
		{Kind: "Create/Note", Class: ClassSuccess}:                        1,
		{Host: "a.example", Kind: "Update/Note", Class: ClassClientError}: 1,
		{Host: "b.example", Kind: "Update/Note", Class: ClassClientError}: 2,
		{Host: "zero.example", Kind: "Delete", Class: ClassGone}:          0,
	}, 2))
	require.NoError(t, s.FlushKinds(ctx, map[KindKey]int64{
		{Kind: "Create/Note", Class: ClassSuccess}: 1,
	}, 0))
	require.NoError(t, s.FlushKinds(ctx, nil, 3))
	// 読めない行は飛ばす。
	mr.HSet("apDeliveryHealth:kind:2026-12-05", "a.example|Create", "1", "|Create|success", "x", "||success", "1", "dropped", "x")

	days, err := s.QueryKinds(ctx)
	require.NoError(t, err)
	require.Len(t, days, KindDays)
	assert.Equal(t, "2026-12-06", days[0].Date)
	assert.Equal(t, "2026-12-05", days[1].Date)
	assert.Equal(t, "2026-11-29", days[KindDays-1].Date)
	assert.Equal(t, []KindCount{
		{Kind: "Create/Note", Class: ClassSuccess, Count: 2},
		{Kind: "Update/Note", Class: ClassClientError, Count: 3},
		{Kind: "Update/Note", Class: ClassSuccess, Count: 3},
	}, days[0].Totals)
	assert.Equal(t, []KindCount{
		{Host: "b.example", Kind: "Update/Note", Class: ClassClientError, Count: 2},
		{Host: "a.example", Kind: "Update/Note", Class: ClassClientError, Count: 1},
	}, days[0].Failures)
	assert.Equal(t, int64(5), days[0].Dropped)
	assert.Equal(t, []KindCount{{Kind: "Create/Note", Class: ClassSuccess, Count: 5}}, days[1].Totals)
	assert.Zero(t, days[1].Dropped)
	assert.Empty(t, days[2].Totals)
	assert.NotNil(t, days[2].Failures, "空でも nil にしない (JSON で null にしない)")
	assert.Equal(t, kindTTL, mr.TTL("apDeliveryHealth:kind:2026-12-06"))
	assert.Equal(t, 9*24*time.Hour, kindTTL)
}

// Redis が無い構成と、空の書き込みは何もしない。
func TestStore_KindsWithoutRedis(t *testing.T) {
	s := NewStore(nil)
	require.NoError(t, s.FlushKinds(context.Background(), map[KindKey]int64{{Kind: "Create", Class: ClassSuccess}: 1}, 1))
	days, err := s.QueryKinds(context.Background())
	require.NoError(t, err)
	assert.Nil(t, days)

	s2, mr := newTestStore(t)
	require.NoError(t, s2.FlushKinds(context.Background(), nil, 0))
	assert.Empty(t, mr.Keys())
}

// 読めないときはエラーを返す (空の表で「失敗なし」と見せない)。
func TestStore_QueryKindsReportsRedisErrors(t *testing.T) {
	s, mr := newTestStore(t)
	// 閉じるとポートを手放し、並行する別のテストの miniredis が拾うとつながってしまう
	// (#4446)。ポートを持ったまま、接続を切る。
	testutil.MiniredisDown(mr)
	_, err := s.QueryKinds(context.Background())
	require.Error(t, err)
	require.Error(t, s.FlushKinds(context.Background(), map[KindKey]int64{{Kind: "Create", Class: ClassSuccess}: 1}, 0))
}

// Stop の最後の書き込みで、種別ごとの数も書く。
func TestService_StopFlushesKinds(t *testing.T) {
	s := newTestService(t, time.Hour)
	s.Start(context.Background())
	s.RecordDelivery("a.example", Outcome{Class: ClassServerError, Status: 502, Kind: "Announce"})
	s.Stop(context.Background())

	days, err := s.QueryKinds(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, days)
	assert.Equal(t, []KindCount{{Kind: "Announce", Class: ClassServerError, Count: 1}}, days[0].Totals)
	assert.Equal(t, []KindCount{{Host: "a.example", Kind: "Announce", Class: ClassServerError, Count: 1}}, days[0].Failures)
}

// nil の Service と、Store の無い Service は何もしない。
func TestService_KindsWithoutStore(t *testing.T) {
	var nilSvc *Service
	days, err := nilSvc.QueryKinds(context.Background())
	require.NoError(t, err)
	assert.Nil(t, days)

	s := NewService(nil, 0, time.Hour)
	s.RecordDelivery("a.example", Outcome{Class: ClassSuccess, Kind: "Create"})
	s.flush(context.Background())
	days, err = s.QueryKinds(context.Background())
	require.NoError(t, err)
	assert.Nil(t, days)
}
