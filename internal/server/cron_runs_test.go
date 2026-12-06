package server

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/cronruns"
)

// cron を登録した後に、登録した全部の cron を一覧として Redis に書く (#3050)。
// 書かないと管理画面と self-check が定期処理を見られない。
func TestRegisterSchedulerJobs_PublishesTheCronList(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := cronruns.NewStore(rdb, "p:")
	runs := queue.NewCronRuns(store)
	drv := newFakeQueueDriver()
	sched := queue.NewScheduler(drv)
	sched.SetCronRuns(runs)
	s := &Server{queueScheduler: sched, cronRuns: runs}

	s.registerSchedulerJobs()

	jobs, err := store.List(context.Background())
	require.NoError(t, err)
	var got []string
	for _, j := range jobs {
		got = append(got, j.TaskType)
	}
	var want []string
	for _, c := range drv.scheduler.calls {
		want = append(want, c.taskType)
	}
	require.NotEmpty(t, want)
	assert.ElementsMatch(t, want, got, "登録した cron がすべて一覧に載る")
	assert.Contains(t, got, queue.TaskTypeClean)
}
