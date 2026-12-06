package queue_test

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

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/cronruns"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// cronDriver keeps the registered crons and handlers so a test can run a
// handler as the worker would.
type cronDriver struct {
	driver.Driver
	sched    *cronScheduler
	handlers map[string]driver.HandlerFunc
}

func (d *cronDriver) Scheduler() driver.Scheduler { return d.sched }
func (d *cronDriver) Server() driver.Server       { return cronServer{d} }

type cronScheduler struct {
	driver.Scheduler
	fail map[string]bool
}

func (s *cronScheduler) Register(_, taskType string, _ []byte, _ ...driver.EnqueueOption) error {
	if s.fail[taskType] {
		return errors.New("register failed")
	}
	return nil
}

type cronServer struct{ d *cronDriver }

func (s cronServer) Handle(taskType string, h driver.HandlerFunc) { s.d.handlers[taskType] = h }
func (s cronServer) Start() error                                 { return nil }
func (s cronServer) Shutdown()                                    {}

func newCronRig(t *testing.T) (*cronDriver, *queue.Scheduler, *queue.Server, *queue.CronRuns, *cronruns.Store) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := cronruns.NewStore(rdb, "p:")
	d := &cronDriver{sched: &cronScheduler{fail: map[string]bool{}}, handlers: map[string]driver.HandlerFunc{}}
	runs := queue.NewCronRuns(store)
	sched, srv := queue.NewScheduler(d), queue.NewServer(d)
	sched.SetCronRuns(runs)
	srv.SetCronRuns(runs)
	return d, sched, srv, runs, store
}

// cron の job だけを記録する。本体の cron もプラグインの cron も、登録と handler
// の共通の経路を通るので記録される。cron でない job は記録しない。登録に失敗した
// cron も一覧に載せる (前の登録が残って発火し続けうるし、走っていないなら
// そう見えるべき) (#3050)。
func TestCronRuns_RecordsOnlyCronJobs(t *testing.T) {
	d, sched, srv, runs, store := newCronRig(t)
	ctx := context.Background()
	d.sched.fail[queue.TaskTypeChartClean] = true

	// handler を先に登録しても、走るときに一覧を見るので記録される。
	srv.Handle(queue.TaskTypeClean, func(ctx context.Context, _ driver.Task) error {
		queue.ReportProcessed(ctx, 2)
		queue.ReportProcessed(ctx, 3)
		return nil
	})
	require.NoError(t, sched.RegisterCleanJob())
	require.NoError(t, sched.RegisterPluginJob("*/10 * * * *", "demo", "tick", nil))
	srv.Handle(queue.PluginTaskType("demo", "tick"), func(context.Context, driver.Task) error { return errors.New("boom") })
	require.Error(t, sched.RegisterChartJobs())
	srv.Handle(queue.TaskTypeChartClean, func(context.Context, driver.Task) error { return nil })
	srv.Handle(queue.TaskTypeDeliver, func(context.Context, driver.Task) error { return nil })
	require.NoError(t, runs.Publish(ctx))

	require.NoError(t, d.handlers[queue.TaskTypeClean](ctx, driver.RawTask{}))
	require.EqualError(t, d.handlers[queue.PluginTaskType("demo", "tick")](ctx, driver.RawTask{}), "boom", "job の結果はそのまま返す")
	require.NoError(t, d.handlers[queue.TaskTypeChartClean](ctx, driver.RawTask{}))
	require.NoError(t, d.handlers[queue.TaskTypeDeliver](ctx, driver.RawTask{}))

	jobs, err := store.List(ctx)
	require.NoError(t, err)
	byType := map[string]cronruns.Status{}
	for _, j := range jobs {
		byType[j.TaskType] = j
	}
	assert.Contains(t, byType, queue.TaskTypeChartClean, "登録に失敗した cron も一覧に載る")
	assert.NotContains(t, byType, queue.TaskTypeDeliver)

	clean := byType[queue.TaskTypeClean]
	require.NotNil(t, clean.Last)
	assert.Equal(t, "0 0 * * *", clean.Cron)
	assert.Equal(t, cronruns.ResultSuccess, clean.Last.Result)
	require.NotNil(t, clean.Last.Processed)
	assert.Equal(t, int64(5), *clean.Last.Processed, "報告した件数を足す")

	tick := byType[queue.PluginTaskType("demo", "tick")]
	require.NotNil(t, tick.Last)
	assert.Equal(t, cronruns.ResultFailure, tick.Last.Result)
	assert.Equal(t, "boom", tick.Last.Error)
	assert.Nil(t, tick.Last.Processed, "報告しない job は件数なし")
	assert.True(t, tick.Failed)
}

// 登録に失敗した起動では、一覧に無い cron の記録を消さない。失敗が無ければ消す。
func TestCronRuns_PublishKeepsRecordsAfterAFailedRegistration(t *testing.T) {
	ctx := context.Background()
	_, sched, _, runs, store := newCronRig(t)
	require.NoError(t, sched.RegisterCleanJob())
	require.NoError(t, sched.RegisterChunkedUploadGCJob())
	require.NoError(t, runs.Publish(ctx))

	// 次の起動: chart の登録が最初の 1 つで失敗して止まり、chunkedUploadGc は試みない。
	d2, sched2, _, _, _ := newCronRig(t)
	runs2 := queue.NewCronRuns(store)
	sched2.SetCronRuns(runs2)
	d2.sched.fail[queue.TaskTypeChartTick] = true
	require.NoError(t, sched2.RegisterCleanJob())
	require.Error(t, sched2.RegisterChartJobs())
	require.NoError(t, runs2.Publish(ctx))
	jobs, err := store.List(ctx)
	require.NoError(t, err)
	var names []string
	for _, j := range jobs {
		names = append(names, j.TaskType)
	}
	assert.Contains(t, names, queue.TaskTypeChunkedUploadGC, "失敗があった起動では消さない")
	assert.Contains(t, names, queue.TaskTypeChartTick)

	// 失敗の無い起動では、登録しなかった cron を消す。
	_, sched3, _, _, _ := newCronRig(t)
	runs3 := queue.NewCronRuns(store)
	sched3.SetCronRuns(runs3)
	require.NoError(t, sched3.RegisterCleanJob())
	require.NoError(t, runs3.Publish(ctx))
	jobs, err = store.List(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, queue.TaskTypeClean, jobs[0].TaskType)
}

// 停止で止められた回は中断と残し、失敗にしない。
func TestCronRuns_StoppedRunIsAborted(t *testing.T) {
	d, sched, srv, runs, store := newCronRig(t)
	require.NoError(t, sched.RegisterCleanJob())
	require.NoError(t, runs.Publish(context.Background()))
	srv.Handle(queue.TaskTypeClean, func(ctx context.Context, _ driver.Task) error { return ctx.Err() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, d.handlers[queue.TaskTypeClean](ctx, driver.RawTask{}), context.Canceled)

	jobs, err := store.List(context.Background())
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, cronruns.ResultAborted, jobs[0].Last.Result)
	assert.False(t, jobs[0].Failed)
}

// driver の期限を超えて終わった回は、中断ではなく失敗と残す。毎回期限を超える
// cron が問題に数えられるように。
func TestCronRuns_DeadlineIsAFailure(t *testing.T) {
	d, sched, srv, runs, store := newCronRig(t)
	require.NoError(t, sched.RegisterCleanJob())
	require.NoError(t, runs.Publish(context.Background()))
	srv.Handle(queue.TaskTypeClean, func(ctx context.Context, _ driver.Task) error {
		<-ctx.Done()
		return fmt.Errorf("clean: %w", ctx.Err())
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	t.Cleanup(cancel)
	require.ErrorIs(t, d.handlers[queue.TaskTypeClean](ctx, driver.RawTask{}), context.DeadlineExceeded)

	jobs, err := store.List(context.Background())
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, cronruns.ResultFailure, jobs[0].Last.Result)
	assert.True(t, jobs[0].Failed)
}

// Redis が無い構成 (store が nil) でも job は動く。
func TestCronRuns_WithoutStore(t *testing.T) {
	d := &cronDriver{sched: &cronScheduler{}, handlers: map[string]driver.HandlerFunc{}}
	runs := queue.NewCronRuns(nil)
	sched, srv := queue.NewScheduler(d), queue.NewServer(d)
	sched.SetCronRuns(runs)
	srv.SetCronRuns(runs)
	require.NoError(t, sched.RegisterCleanJob())
	called := false
	srv.Handle(queue.TaskTypeClean, func(context.Context, driver.Task) error { called = true; return nil })
	require.NoError(t, runs.Publish(context.Background()))
	require.NoError(t, d.handlers[queue.TaskTypeClean](context.Background(), driver.RawTask{}))
	assert.True(t, called)

	// 配線しない (nil) ときも包まない。
	var nilRuns *queue.CronRuns
	srv2 := queue.NewServer(d)
	srv2.SetCronRuns(nilRuns)
	srv2.Handle("x", func(context.Context, driver.Task) error { return nil })
	require.NoError(t, d.handlers["x"](context.Background(), driver.RawTask{}))
	require.NoError(t, nilRuns.Publish(context.Background()))
}

// cron の外で呼んでも何もしない。
func TestReportProcessed_OutsideCronJob(t *testing.T) {
	queue.ReportProcessed(context.Background(), 1)
	_, processed := queue.WithProcessedCount(context.Background())
	assert.Nil(t, processed(), "報告しなければ件数なし")
}
