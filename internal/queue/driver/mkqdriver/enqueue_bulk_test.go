package mkqdriver_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/elythia-network/mkq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/driver/mkqdriver"
	"github.com/elythia-network/elythia/internal/testutil"
)

func pendingPayloads(t *testing.T, d *mkqdriver.Driver, queueName string) []string {
	t.Helper()
	tasks, err := d.Inspector().ListPendingTasks(queueName, 1, 100)
	require.NoError(t, err)
	out := make([]string, len(tasks))
	for i, task := range tasks {
		out[i] = string(task.Payload)
	}
	return out
}

func TestEnqueueBulk_AddsEveryPayload(t *testing.T) {
	d := newDriver(t)
	bulk := d.Client().(driver.BulkClient)
	ctx := context.Background()

	_, err := bulk.EnqueueBulk(ctx, "test:bulk", nil, driver.WithQueue("deliver"))
	require.NoError(t, err)
	_, err = bulk.EnqueueBulk(ctx, "test:bulk", [][]byte{[]byte(`{"n":1}`), []byte(`{"n":2}`)}, driver.WithQueue("deliver"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{`{"n":1}`, `{"n":2}`}, pendingPayloads(t, d, "deliver"))

	// 重複は、Enqueue と同じく成功として扱い、積まない。
	for range 2 {
		_, err = bulk.EnqueueBulk(ctx, "test:uniq", [][]byte{[]byte(`{"u":1}`), []byte(`{"u":1}`)}, driver.WithQueue("inbox"), driver.WithUniqueUntilFinished())
		require.NoError(t, err)
	}
	assert.Len(t, pendingPayloads(t, d, "inbox"), 1)
}

// 埋め込めない payload が混ざっても、全部を 1 回ずつ積む。
func TestEnqueueBulk_BrokenJSONFallsBack(t *testing.T) {
	d := newDriver(t)
	bad := []byte(`{"a":}`)
	_, err := d.Client().(driver.BulkClient).EnqueueBulk(context.Background(), "test:raw", [][]byte{[]byte(`{"n":1}`), bad}, driver.WithQueue("deliver"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{`{"n":1}`, string(bad)}, pendingPayloads(t, d, "deliver"))
}

func TestEnqueueBulk_RejectsBadQueues(t *testing.T) {
	bulk := newDriver(t).Client().(driver.BulkClient)
	_, err := bulk.EnqueueBulk(context.Background(), "test:bulk", [][]byte{[]byte(`{}`)})
	require.ErrorContains(t, err, "requires WithQueue")
	_, err = bulk.EnqueueBulk(context.Background(), "test:bulk", [][]byte{[]byte(`{}`)}, driver.WithQueue("nope"))
	require.ErrorContains(t, err, "unknown queue")
}

// faultyConn swaps the exchange after arm for a fault. 1 回の書き込みが
// 1 往復分になる (小さな payload のパイプラインは 1 回で書かれる)。
type faultyConn struct {
	net.Conn
	faults *faults
	reply  []byte
	broken bool
}

type faults struct {
	mu sync.Mutex
	// loseReply は、次の書き込みを Redis に届け、応答だけを失う。
	loseReply bool
	// refuse は、次の書き込みを届けず、この応答を返す。
	refuse string
}

func (c *faultyConn) Write(b []byte) (int, error) {
	c.faults.mu.Lock()
	defer c.faults.mu.Unlock()
	if c.faults.refuse != "" {
		c.reply, c.faults.refuse = []byte(c.faults.refuse), ""
		return len(b), nil
	}
	if c.faults.loseReply {
		c.broken, c.faults.loseReply = true, false
	}
	return c.Conn.Write(b)
}

func (c *faultyConn) Read(b []byte) (int, error) {
	if len(c.reply) > 0 {
		n := copy(b, c.reply)
		c.reply = c.reply[n:]
		return n, nil
	}
	if c.broken {
		// 応答が来るまで待ってから捨てる (スクリプトは走り終えている)。
		_, _ = c.Conn.Read(b)
		return 0, errLostReply
	}
	return c.Conn.Read(b)
}

var errLostReply = errors.New("connection reset by test")

func newFaultyDriver(t *testing.T) (*mkqdriver.Driver, *faults) {
	t.Helper()
	testutil.SkipIfNoDocker(t)
	flushRedis(t)
	f := &faults{}
	d, err := mkqdriver.New(context.Background(), mkqdriver.Config{
		Redis: redis.UniversalOptions{
			Addrs: []string{testRedis.Addr},
			Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return &faultyConn{Conn: conn, faults: f}, nil
			},
		},
		Concurrency: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	// 接続を張り、スクリプトを読み込ませておく。
	_, err = d.Client().(driver.BulkClient).EnqueueBulk(context.Background(), "test:warm", [][]byte{[]byte(`{"w":1}`), []byte(`{"w":2}`)}, driver.WithQueue("deliver"))
	require.NoError(t, err)
	return d, f
}

// 応答を失った往復は、積まれたか分からない。送り直すと二重に配る。
func TestEnqueueBulk_DoesNotResendAnUnknownOutcome(t *testing.T) {
	d, f := newFaultyDriver(t)
	f.mu.Lock()
	f.loseReply = true
	f.mu.Unlock()

	failed, err := d.Client().(driver.BulkClient).EnqueueBulk(context.Background(), "test:bulk", [][]byte{[]byte(`{"n":1}`), []byte(`{"n":2}`)}, driver.WithQueue("deliver"))
	require.ErrorIs(t, err, mkq.ErrAddOutcomeUnknown)
	assert.Zero(t, failed)
	assert.ElementsMatch(t, []string{`{"w":1}`, `{"w":2}`, `{"n":1}`, `{"n":2}`}, pendingPayloads(t, d, "deliver"), "Redis ran the scripts once")
}

// 積まれていないと分かっているものは、1 件ずつ積み直す。
func TestEnqueueBulk_AddsAgainWhatRedisRefused(t *testing.T) {
	d, f := newFaultyDriver(t)
	f.mu.Lock()
	f.refuse = strings.Repeat("-LOADING Redis is loading the dataset in memory\r\n", 2)
	f.mu.Unlock()

	_, err := d.Client().(driver.BulkClient).EnqueueBulk(context.Background(), "test:bulk", [][]byte{[]byte(`{"n":1}`), []byte(`{"n":2}`)}, driver.WithQueue("deliver"))
	require.NoError(t, err)
	assert.Empty(t, f.refuse, "the refusal was used")
	assert.ElementsMatch(t, []string{`{"w":1}`, `{"w":2}`, `{"n":1}`, `{"n":2}`}, pendingPayloads(t, d, "deliver"))
}

// 結果の分からないものがあっても、後ろの、積まれていないと分かるものは積む。
func TestEnqueueBulk_KeepsGoingAfterAnUnknownOutcome(t *testing.T) {
	d, f := newFaultyDriver(t)
	f.mu.Lock()
	f.refuse = "-ERR something else\r\n-LOADING Redis is loading the dataset in memory\r\n"
	f.mu.Unlock()

	failed, err := d.Client().(driver.BulkClient).EnqueueBulk(context.Background(), "test:bulk", [][]byte{[]byte(`{"n":1}`), []byte(`{"n":2}`)}, driver.WithQueue("deliver"))
	require.ErrorIs(t, err, mkq.ErrAddOutcomeUnknown)
	assert.Zero(t, failed)
	assert.ElementsMatch(t, []string{`{"w":1}`, `{"w":2}`, `{"n":2}`}, pendingPayloads(t, d, "deliver"))
}

func TestEnqueueBulk_ClosedDriverFails(t *testing.T) {
	d := newDriver(t)
	bulk := d.Client().(driver.BulkClient)
	require.NoError(t, d.Close())
	failed, err := bulk.EnqueueBulk(context.Background(), "test:bulk", [][]byte{[]byte(`{"n":1}`), []byte(`{"n":2}`)}, driver.WithQueue("deliver"))
	require.Error(t, err)
	assert.Zero(t, failed)
}
