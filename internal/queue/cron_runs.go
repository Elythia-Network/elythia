package queue

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/elythia-network/elythia/internal/queue/cronruns"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// CronRuns records the runs of the cron jobs of this process (#3050).
//
// **記録はここ 2 か所だけで足りる。** cron はすべて Scheduler.register を、
// handler はすべて Server.Handle を通るので、register が一覧に足した種類の
// handler を Server.Handle が包む。cron や handler を足したときに、記録を
// 書き忘れようがない。cron を登録するのは queue を回すプロセスだけ
// (registerSchedulerJobs) なので、走るかどうかの判定はこのプロセスの一覧で
// 足り、job ごとに Redis へ聞かない。
type CronRuns struct {
	store *cronruns.Store
	mu    sync.RWMutex
	specs map[string]string
	// failed は登録に失敗した cron があったか。あれば Publish は一覧から消さない
	// (試みなかった cron が一覧と記録から黙って消えるのを避ける)。
	failed bool
}

// NewCronRuns returns a CronRuns writing to store. store may be nil (no
// Redis): the registry still works and nothing is written.
func NewCronRuns(store *cronruns.Store) *CronRuns {
	return &CronRuns{store: store, specs: make(map[string]string)}
}

func (c *CronRuns) add(taskType, spec string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.specs[taskType] = spec
}

func (c *CronRuns) registerFailed() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
}

func (c *CronRuns) scheduled(taskType string) bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.specs[taskType]
	return ok
}

// Publish writes the cron jobs registered so far as the registered
// schedules, removing the records of jobs no longer registered unless a
// registration failed. Call it after every Register* (registerSchedulerJobs).
func (c *CronRuns) Publish(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	specs := make(map[string]string, len(c.specs))
	for k, v := range c.specs {
		specs[k] = v
	}
	prune := !c.failed
	c.mu.RUnlock()
	return c.store.PublishSchedules(ctx, specs, prune)
}

// wrap returns h recording each run when taskType is a cron job.
//
// 一覧に載るかどうかは走るときに見る (handler の登録と cron の登録の順に
// 依らない)。記録に失敗しても job は止めない (観測のために処理を落とさない)。
func (c *CronRuns) wrap(taskType string, h driver.HandlerFunc) driver.HandlerFunc {
	if c == nil {
		return h
	}
	return func(ctx context.Context, t driver.Task) error {
		if !c.scheduled(taskType) {
			return h(ctx, t)
		}
		started, err := c.store.Start(ctx, taskType)
		if err != nil {
			slog.Warn("cron runs: could not record the start", "task", taskType, "err", err)
		}
		jobCtx, processed := WithProcessedCount(ctx)
		runErr := h(jobCtx, t)
		recorded := runErr
		if errors.Is(ctx.Err(), context.Canceled) && errors.Is(runErr, context.Canceled) {
			// 停止・ワーカーの縮小・ロックの喪失で取り消された回は、job の失敗では
			// ないので中断と残す。
			// 期限切れ (driver の handler の期限、DeadlineExceeded) は失敗のまま。
			// 中断にすると、毎回期限を超えて終わる cron が問題に数えられない。
			recorded = cronruns.ErrAborted
		}
		if err := c.store.Finish(context.WithoutCancel(ctx), taskType, started, recorded, processed()); err != nil {
			slog.Warn("cron runs: could not record the end", "task", taskType, "err", err)
		}
		return runErr
	}
}

type processedKey struct{}

type processedCounter struct {
	mu       sync.Mutex
	n        int64
	reported bool
}

func (p *processedCounter) value() *int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reported {
		return nil
	}
	n := p.n
	return &n
}

// WithProcessedCount returns ctx carrying a counter for ReportProcessed, and a
// function returning the reported count (nil when nothing was reported).
func WithProcessedCount(ctx context.Context) (context.Context, func() *int64) {
	counter := &processedCounter{}
	return context.WithValue(ctx, processedKey{}, counter), counter.value
}

// ReportProcessed adds n to the count of what the running cron job did (rows
// deleted, items sent, ...). A job that never calls it is recorded as having
// run without a count. It does nothing outside a cron job.
//
// 0 も報告する (呼ぶと「数えたが何もしなかった」になり、呼ばないと「件数なし」)。
func ReportProcessed(ctx context.Context, n int64) {
	p, ok := ctx.Value(processedKey{}).(*processedCounter)
	if !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n += n
	p.reported = true
}
