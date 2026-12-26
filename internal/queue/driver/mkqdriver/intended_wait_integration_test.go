package mkqdriver_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue/driver"
)

// countingObserver counts what the server reports.
type countingObserver struct {
	mu           sync.Mutex
	waits, procs int
}

func (o *countingObserver) ObserveDispatchWait(string, time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.waits++
}

func (o *countingObserver) ObserveProcessing(string, time.Duration, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.procs++
}

func (o *countingObserver) counts() (waits, procs int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.waits, o.procs
}

// 遅延を付けて積んだ job の印が Redis を通って worker まで届き、待ち時間に
// 数えない。遅延の無い job は数える。
func TestDispatchWait_LeavesOutDelayedJobs(t *testing.T) {
	d := newDriver(t)
	obs := &countingObserver{}
	srv := d.Server()
	srv.(interface{ SetObserver(driver.Observer) }).SetObserver(obs)
	srv.Handle("task:wait", func(context.Context, driver.Task) error { return nil })
	c := d.Client()
	ctx := context.Background()
	for _, payload := range []string{`{"a":1}`, "not json"} {
		require.NoError(t, c.Enqueue(ctx, "task:wait", []byte(payload), driver.WithQueue("maintenance"), driver.WithProcessIn(50*time.Millisecond)))
	}
	require.NoError(t, c.Enqueue(ctx, "task:wait", []byte(`{"a":2}`), driver.WithQueue("maintenance")))
	require.NoError(t, srv.Start())
	t.Cleanup(srv.Shutdown)
	require.Eventually(t, func() bool { _, procs := obs.counts(); return procs == 3 }, 15*time.Second, 20*time.Millisecond)
	waits, _ := obs.counts()
	assert.Equal(t, 1, waits)
}

// cron の発火は ID の接頭辞で見分ける。mkq が付ける ID の形が変わったら落とす。
func TestScheduledJobIDsStartWithRepeat(t *testing.T) {
	d := newDriver(t)
	require.NoError(t, d.Scheduler().Register("0 0 * * *", "task:nightly", nil, driver.WithQueue("maintenance")))
	ids, err := testRedis.Client.ZRange(context.Background(), "bull:maintenance:delayed", 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, ids, 1)
	assert.Regexp(t, `^repeat:task:nightly:\d+$`, ids[0])
}
