package cronruns

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/testutil"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newTestStore(t *testing.T) (*Store, *miniredis.Miniredis, *clock) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	s := NewStore(rdb, "p:")
	c := &clock{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	s.SetClockForTest(c.Now, time.UTC)
	return s, mr, c
}

func n64(v int64) *int64 { return &v }

// 一覧を書き直すとき、式の変わらない cron は最初に登録した時刻を残し、式の
// 変わった cron は登録し直した時刻にする。一覧から消えた cron は、記録ごと消す。
func TestStore_PublishSchedules(t *testing.T) {
	s, mr, c := newTestStore(t)
	ctx := context.Background()
	first := c.now
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"a": "0 0 * * *", "b": "*/5 * * * *", "gone": "0 1 * * *"}, true))
	_, err := s.Start(ctx, "gone")
	require.NoError(t, err)

	c.now = first.Add(time.Hour)
	// 登録に失敗した起動 (prune なし) では、一覧に無い cron を消さない。
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"a": "0 0 * * *"}, false))
	assert.NotEmpty(t, mr.HGet("p:cron:schedules", "gone"))
	assert.NotEmpty(t, mr.HGet("p:cron:runs", "gone"))
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"a": "0 0 * * *", "b": "*/10 * * * *"}, true))

	jobs, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	assert.Equal(t, "a", jobs[0].TaskType)
	assert.True(t, jobs[0].RegisteredAt.Equal(first), "式が同じなら最初の登録時刻を残す")
	assert.Equal(t, "*/10 * * * *", jobs[1].Cron)
	assert.True(t, jobs[1].RegisteredAt.Equal(c.now), "式が変われば登録し直した時刻")
	assert.False(t, mr.Exists("p:cron:runs") && mr.HGet("p:cron:runs", "gone") != "", "一覧から消えた cron の記録は消す")
}

// 走るたびに最後の 1 回分を上書きし、最後の成功と最後に何かした時刻は持ち越す。
func TestStore_StartAndFinish(t *testing.T) {
	s, _, c := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"job": "0 0 * * *"}, true))
	get := func() *Run {
		t.Helper()
		jobs, err := s.List(ctx)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		return jobs[0].Last
	}

	started, err := s.Start(ctx, "job")
	require.NoError(t, err)
	r := get()
	assert.Equal(t, ResultRunning, r.Result)
	assert.Nil(t, r.FinishedAt)

	c.now = c.now.Add(1500 * time.Millisecond)
	require.NoError(t, s.Finish(ctx, "job", started, nil, n64(3)))
	r = get()
	assert.Equal(t, ResultSuccess, r.Result)
	assert.Equal(t, int64(1500), r.DurationMs)
	require.NotNil(t, r.LastActiveAt)
	activeAt := *r.LastActiveAt
	assert.True(t, r.LastSuccessAt.Equal(activeAt))

	// 件数 0 の成功: 最後の成功は進み、最後に何かした時刻は残る。
	c.now = c.now.Add(time.Hour)
	started, err = s.Start(ctx, "job")
	require.NoError(t, err)
	assert.Equal(t, ResultRunning, get().Result)
	assert.True(t, get().LastActiveAt.Equal(activeAt), "始めた時点でも持ち越す")
	require.NoError(t, s.Finish(ctx, "job", started, nil, n64(0)))
	r = get()
	jobsOK, err := s.List(ctx)
	require.NoError(t, err)
	assert.False(t, jobsOK[0].Failed)
	assert.True(t, r.LastSuccessAt.Equal(c.now))
	assert.True(t, r.LastActiveAt.Equal(activeAt))
	successAt := *r.LastSuccessAt

	// 失敗: エラーを短く残し、最後の成功は進めない。
	c.now = c.now.Add(time.Hour)
	started, err = s.Start(ctx, "job")
	require.NoError(t, err)
	require.NoError(t, s.Finish(ctx, "job", started, errors.New(strings.Repeat("あ", maxErrorLen+10)), nil))
	r = get()
	jobs, err := s.List(ctx)
	require.NoError(t, err)
	assert.True(t, jobs[0].Failed, "最後の回が失敗した")
	assert.Equal(t, ResultFailure, r.Result)
	assert.Equal(t, maxErrorLen, len([]rune(r.Error)))
	assert.Nil(t, r.Processed)
	assert.True(t, r.LastSuccessAt.Equal(successAt))
}

// 停止で止めた回は中断と残し、失敗とは数えない。
func TestStore_FinishAborted(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"job": "0 0 * * *"}, true))
	started, err := s.Start(ctx, "job")
	require.NoError(t, err)
	require.NoError(t, s.Finish(ctx, "job", started, ErrAborted, nil))
	jobs, err := s.List(ctx)
	require.NoError(t, err)
	assert.Equal(t, ResultAborted, jobs[0].Last.Result)
	assert.Empty(t, jobs[0].Last.Error)
	assert.False(t, jobs[0].Failed)
	assert.Nil(t, jobs[0].Last.LastSuccessAt)
}

// 前の回が長引いて後の回が先に始まったら、前の回の終わりは後の回の記録を
// 上書きしない (最後の成功の時刻だけを足す)。
func TestStore_FinishOfAnOverlappedRun(t *testing.T) {
	s, _, c := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"job": "* * * * *"}, true))
	first, err := s.Start(ctx, "job")
	require.NoError(t, err)
	c.now = c.now.Add(time.Minute)
	second, err := s.Start(ctx, "job")
	require.NoError(t, err)
	c.now = c.now.Add(time.Second)
	require.NoError(t, s.Finish(ctx, "job", first, nil, n64(1)))

	jobs, err := s.List(ctx)
	require.NoError(t, err)
	r := jobs[0].Last
	assert.True(t, r.StartedAt.Equal(second))
	assert.Equal(t, ResultRunning, r.Result, "後の回の記録を残す")
	require.NotNil(t, r.LastSuccessAt)
	assert.True(t, r.LastSuccessAt.Equal(c.now))
	require.NotNil(t, r.LastActiveAt)
}

// 止まったかは、最後に始めた時刻 (一度も走っていなければ登録した時刻) から
// 2 回分の予定と猶予を過ぎたかで決める。次の予定と、最後の回の失敗も出す。
func TestStore_ListStaleAndNext(t *testing.T) {
	s, mr, c := newTestStore(t)
	ctx := context.Background()
	base := c.now // 12:00
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"hourly": "0 * * * *", "never": "30 * * * *", "bad": "not a cron"}, true))
	started, err := s.Start(ctx, "hourly")
	require.NoError(t, err)
	require.NoError(t, s.Finish(ctx, "hourly", started, nil, nil))
	// 読めない記録は無いものとして扱う。
	mr.HSet("p:cron:schedules", "broken", "{")

	at := func(d time.Duration) map[string]Status {
		t.Helper()
		c.now = base.Add(d)
		jobs, err := s.List(ctx)
		require.NoError(t, err)
		m := map[string]Status{}
		for _, j := range jobs {
			m[j.TaskType] = j
		}
		return m
	}

	m := at(time.Hour + 30*time.Minute) // 13:30: 13:00 を 1 回飛ばしただけ
	assert.NotContains(t, m, "broken")
	assert.False(t, m["hourly"].Stale, "1 回の遅れでは止まったとしない")
	require.NotNil(t, m["hourly"].NextRunAt)
	assert.True(t, m["hourly"].NextRunAt.Equal(base.Add(2*time.Hour)))
	assert.False(t, m["bad"].Stale)
	assert.Nil(t, m["bad"].NextRunAt, "読めない式は次の予定を出さない")

	m = at(2*time.Hour + time.Minute) // 14:01: 13:00 と 14:00 の 2 回分 + ちょうど猶予
	assert.False(t, m["hourly"].Stale, "猶予の内")
	m = at(2*time.Hour + time.Minute + time.Second)
	assert.True(t, m["hourly"].Stale)
	assert.False(t, m["hourly"].Failed)

	// 一度も走っていない job は登録した時刻 (12:00) から数える: 12:30 と 13:30。
	m = at(time.Hour + 31*time.Minute)
	assert.False(t, m["never"].Stale, "猶予の内")
	m = at(time.Hour + 31*time.Minute + time.Second)
	assert.Nil(t, m["never"].Last)
	assert.True(t, m["never"].Stale)
}

// nil の Store (Redis が無い構成) は何もしない。
func TestStore_Nil(t *testing.T) {
	assert.Nil(t, NewStore(nil, "p:"))
	var s *Store
	ctx := context.Background()
	require.NoError(t, s.PublishSchedules(ctx, map[string]string{"a": "* * * * *"}, true))
	_, err := s.Start(ctx, "a")
	require.NoError(t, err)
	require.NoError(t, s.Finish(ctx, "a", time.Time{}, nil, nil))
	jobs, err := s.List(ctx)
	require.NoError(t, err)
	assert.Nil(t, jobs)
}

// Redis が使えないときはエラーを返す。
func TestStore_RedisErrors(t *testing.T) {
	mr := miniredis.RunT(t)
	// 再接続の試行で待たない。
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = rdb.Close() })
	s := NewStore(rdb, "p:")
	ctx := context.Background()
	// 閉じるとポートを手放し、並行する別のテストの miniredis が拾うとつながってしまう
	// (#4446)。ポートを持ったまま、接続を切る。
	testutil.MiniredisDown(mr)
	require.Error(t, s.PublishSchedules(ctx, map[string]string{"a": "* * * * *"}, true))
	_, err := s.Start(ctx, "a")
	require.Error(t, err)
	require.Error(t, s.Finish(ctx, "a", time.Time{}, nil, nil))
	_, err = s.List(ctx)
	require.Error(t, err)
}
