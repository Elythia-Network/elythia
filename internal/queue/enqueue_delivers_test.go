package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/testutil"
)

func deliverPayloads(n int) []queue.DeliverPayload {
	out := make([]queue.DeliverPayload, n)
	for i := range out {
		out[i] = queue.DeliverPayload{Inbox: fmt.Sprintf("https://r%d.example/inbox", i), Body: []byte(`{"type":"Create"}`), KeyID: "k"}
	}
	return out
}

// EnqueueDelivers stores the same jobs EnqueueDeliver does (#4585).
func TestClient_EnqueueDelivers_SameJobsAsEnqueueDeliver(t *testing.T) {
	testutil.SkipIfNoDocker(t)
	flushTestRedis(t)
	c := queue.NewClient(newDriver(t))
	c.SetPolicy(queue.QueueName, queue.Policy{MaxAttempts: 8})
	want := deliverPayloads(3)

	_, err := c.EnqueueDelivers(want[:2], driver.WithMaxRetry(4))
	require.NoError(t, err)
	require.NoError(t, c.EnqueueDeliver(want[2], driver.WithMaxRetry(4)))

	tasks := listPending(t, newInspector(t), queue.QueueName)
	require.Len(t, tasks, 3)
	var got []queue.DeliverPayload
	for _, task := range tasks {
		assert.Equal(t, queue.TaskTypeDeliver, task.Type)
		assert.JSONEq(t, string(tasks[0].Opts), string(task.Opts))
		var p queue.DeliverPayload
		require.NoError(t, json.Unmarshal(task.Payload, &p))
		got = append(got, p)
	}
	assert.ElementsMatch(t, want, got)
	assert.Equal(t, 5, jobAttempts(t, tasks[0]))
}

type plainDriver struct {
	driver.Driver
	client driver.Client
}

func (d plainDriver) Client() driver.Client       { return d.client }
func (d plainDriver) Inspector() driver.Inspector { return nil }

// oneByOneClient fails the payload at failAt (-1: none).
type oneByOneClient struct {
	calls  int
	failAt int
}

var errEnqueue = errors.New("redis down")

func (c *oneByOneClient) Enqueue(context.Context, string, []byte, ...driver.EnqueueOption) error {
	c.calls++
	if c.calls-1 == c.failAt {
		return errEnqueue
	}
	return nil
}

func (c *oneByOneClient) Close() error { return nil }

type bulkClient struct {
	oneByOneClient
	sizes []int
	// failCalls は失敗させる呼び出しの番号 (0 始まり)。
	failCalls []int
}

func (c *bulkClient) EnqueueBulk(_ context.Context, taskType string, payloads [][]byte, _ ...driver.EnqueueOption) (int, error) {
	c.sizes = append(c.sizes, len(payloads))
	if slices.Contains(c.failCalls, len(c.sizes)-1) {
		return 7, errEnqueue
	}
	return 0, nil
}

// The jobs are split into round trips of a bounded size, and one failure does
// not give up on the rest; two in a row do.
func TestClient_EnqueueDelivers_SplitsAndStops(t *testing.T) {
	inner := &bulkClient{}
	c := queue.NewClient(plainDriver{client: inner})
	_, err := c.EnqueueDelivers(deliverPayloads(450))
	require.NoError(t, err)
	assert.Equal(t, []int{200, 200, 50}, inner.sizes)
	assert.Zero(t, inner.calls)

	for _, tt := range []struct {
		failCalls []int
		sizes     []int
	}{
		{[]int{1}, []int{200, 200, 200, 200, 50}},
		{[]int{1, 3}, []int{200, 200, 200, 200, 50}},
		{[]int{1, 2}, []int{200, 200, 200}},
	} {
		inner = &bulkClient{failCalls: tt.failCalls}
		c = queue.NewClient(plainDriver{client: inner})
		failed, err := c.EnqueueDelivers(deliverPayloads(850))
		require.ErrorIs(t, err, errEnqueue)
		assert.Equal(t, 207, failed, "the first failure is reported")
		assert.Equal(t, tt.sizes, inner.sizes)
	}
}

func TestClient_EnqueueDelivers_WithoutBulk(t *testing.T) {
	inner := &oneByOneClient{failAt: 3}
	c := queue.NewClient(plainDriver{client: inner})
	_, err := c.EnqueueDelivers(deliverPayloads(3))
	require.NoError(t, err)
	failed, err := c.EnqueueDelivers(deliverPayloads(3))
	require.ErrorIs(t, err, errEnqueue)
	assert.Zero(t, failed)
	assert.Equal(t, 4, inner.calls)
}
