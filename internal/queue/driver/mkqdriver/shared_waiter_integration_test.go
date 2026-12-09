package mkqdriver_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/driver/mkqdriver"
	"github.com/elythia-network/elythia/internal/testutil"
)

// blockedBZPopMin counts the connections named clientName that are
// blocked in BZPOPMIN right now.
func blockedBZPopMin(t *testing.T, clientName string) int {
	t.Helper()
	list, err := testRedis.Client.ClientList(context.Background()).Result()
	require.NoError(t, err)
	n := 0
	for line := range strings.SplitSeq(strings.TrimSpace(list), "\n") {
		var name, cmd, flags string
		for f := range strings.FieldsSeq(line) {
			k, v, _ := strings.Cut(f, "=")
			switch k {
			case "name":
				name = v
			case "cmd":
				cmd = v
			case "flags":
				flags = v
			}
		}
		if name == clientName && cmd == "bzpopmin" && strings.Contains(flags, "b") {
			n++
		}
	}
	return n
}

// waitBlocked waits until exactly want connections are blocked in
// BZPOPMIN and stay that way for a while, so a count that would keep
// climbing past want is not caught on its way up.
func waitBlocked(t *testing.T, clientName string, want int, msg string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	stableSince := time.Time{}
	got := -1
	for time.Now().Before(deadline) {
		got = blockedBZPopMin(t, clientName)
		switch {
		case got != want:
			stableSince = time.Time{}
		case stableSince.IsZero():
			stableSince = time.Now()
		case time.Since(stableSince) >= 500*time.Millisecond:
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s: %d connections blocked in BZPOPMIN, want %d", msg, got, want)
}

// TestServer_IdleWorkersShareOneMarkerWait pins #4392: the single-slot
// Workers of one queue wait for work through one shared BZPOPMIN, so an
// idle server holds one blocked connection per queue rather than one per
// Worker, and the shared wait comes back after the pool is resized to
// zero and grown again.
func TestServer_IdleWorkersShareOneMarkerWait(t *testing.T) {
	testutil.SkipIfNoDocker(t)
	flushRedis(t)

	const clientName = "mkqdriver-shared-wait-4392"
	d, err := mkqdriver.New(context.Background(), mkqdriver.Config{
		Redis: redis.UniversalOptions{
			Addrs:      []string{testRedis.Addr},
			ClientName: clientName,
		},
		QueueConcurrency: map[string]int{"deliver": 8},
		// 既定 (100ms から倍にしていく) だと、起動直後に共有の BZPOPMIN が
		// 頻繁に切れて撃ち直され、数えた瞬間に want を下回る谷を拾いうる。
		IdlePollInterval: 30 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })

	queues, err := d.Inspector().Queues()
	require.NoError(t, err)
	require.Contains(t, queues, "deliver")

	srv := d.Server()
	done := make(chan struct{}, 16)
	srv.Handle("shared:noop", func(context.Context, driver.Task) error {
		done <- struct{}{}
		return nil
	})
	require.NoError(t, srv.Start())
	t.Cleanup(srv.Shutdown)
	require.Equal(t, 8, d.WorkerCount("deliver"))

	// 共有しないと、deliver の 8 本と、他のキューの既定の本数 (inbox 16 など) が
	// それぞれ待つので、合計で 44 本になる。
	waitBlocked(t, clientName, len(queues), "idle after Start")

	enqueueAndWait := func(phase string) {
		t.Helper()
		require.NoError(t, d.Client().Enqueue(context.Background(), "shared:noop", nil,
			driver.WithQueue("deliver")))
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: job was not processed", phase)
		}
	}
	enqueueAndWait("after Start")

	require.NoError(t, d.Resize("deliver", 0))
	waitBlocked(t, clientName, len(queues)-1, "deliver resized to 0")

	require.NoError(t, d.Resize("deliver", 3))
	waitBlocked(t, clientName, len(queues), "deliver resized back to 3")
	enqueueAndWait("after Resize back")
}
