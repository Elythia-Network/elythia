package mkqdriver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/mkq"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// **配送の job の data は、mkq が検査し直さなくなっても同じバイト列で載り、
// 管理画面の一覧と worker には積んだ payload がそのまま届く** (#4274)。本文は
// 日本語と HTML の混ざったもの (DeliverService の json.Marshal と同じく < は
// エスケープ済み)。
func TestFramedPayload_DeliverJobDataIsUnchangedThroughMkq(t *testing.T) {
	d := newDriver(t)
	payload, err := queue.DeliverPayload{
		Inbox: "https://remote.example/inbox",
		Body:  []byte(`{"type":"Create","object":{"content":"<p>今日は\"晴れ\"&</p>"}}`),
		KeyID: "k", SignerUserID: "u1", Digest: "SHA-256=x",
	}.MarshalJSON()
	require.NoError(t, err)
	require.NoError(t, d.Client().Enqueue(context.Background(), queue.TaskTypeDeliver, payload,
		driver.WithQueue("deliver"), driver.WithVerbatimJSONPayload()))

	// #4274 より前は mkq が json.Marshal で書いていた。その形と同じバイト列であること。
	want, err := json.Marshal(struct {
		Type     string          `json:"type"`
		BodyJSON json.RawMessage `json:"bodyJson"`
	}{queue.TaskTypeDeliver, payload})
	require.NoError(t, err)
	assert.Equal(t, string(want), jobData(t, "deliver"), "the same bytes json.Marshal wrote before #4274")

	pending, err := d.Inspector().ListPendingTasks("deliver", 1, 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, queue.TaskTypeDeliver, pending[0].Type)
	assert.Equal(t, string(payload), string(pending[0].Payload), "admin/queue/jobs reads the payload as enqueued")

	got := receiveOne(t, d.Server(), queue.TaskTypeDeliver)()
	assert.Equal(t, string(payload), string(got))
	p, err := queue.DecodeDeliverPayload(got)
	require.NoError(t, err)
	assert.Equal(t, "u1", p.SignerUserID)
}

// **途中で切れた data の job は、handler に渡さず、attempts が残っていても
// 再試行せずに failed にする** (#4407。#4274 では attempts を使い切るまで
// 再試行していた)。管理画面の一覧は、その 1 件のために全体を落とさず、中身を出さずに
// 大きさだけを出す (伏せる処理は payload の一番上の欄しか見ないため)。
func TestFramedPayload_TruncatedJobDataIsNotHandled(t *testing.T) {
	d := newDriver(t)
	ctx := context.Background()
	enqueue := func(body string) string {
		payload, err := queue.DeliverPayload{Inbox: "https://remote.example/inbox", Body: []byte(body), KeyID: "k"}.MarshalJSON()
		require.NoError(t, err)
		require.NoError(t, d.Client().Enqueue(ctx, queue.TaskTypeDeliver, payload,
			driver.WithQueue("deliver"), driver.WithVerbatimJSONPayload(), driver.WithMaxRetry(1)))
		return string(payload)
	}
	enqueue(`{"type":"Create","id":"broken","secret":"do-not-show"}`)
	keys, err := testRedis.Client.Keys(ctx, "bull:deliver:[0-9]*").Result()
	require.NoError(t, err)
	require.Len(t, keys, 1)
	brokenKey := keys[0]
	good := enqueue(`{"type":"Create","id":"good"}`)

	data, err := testRedis.Client.HGet(ctx, brokenKey, "data").Result()
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(data, "}}"))
	// 外側と payload の閉じ括弧を落とす (本文の閉じ括弧で終わる)。
	truncated := data[:len(data)-2]
	require.NoError(t, testRedis.Client.HSet(ctx, brokenKey, "data", truncated).Err())

	pending, err := d.Inspector().ListPendingTasks("deliver", 1, 10)
	require.NoError(t, err, "one unreadable job must not fail the whole page")
	require.Len(t, pending, 2)
	payloads := map[string]string{}
	for _, p := range pending {
		assert.Equal(t, queue.TaskTypeDeliver, p.Type, "the task type falls back to the job name")
		payloads[p.ID] = string(p.Payload)
	}
	brokenID := strings.TrimPrefix(brokenKey, "bull:deliver:")
	placeholder := fmt.Sprintf("unreadable job data (%d bytes)", len(truncated))
	assert.Equal(t, placeholder, payloads[brokenID], "the unreadable job is listed without its data")
	for id, payload := range payloads {
		if id != brokenID {
			assert.Equal(t, good, payload, "a readable job is listed as enqueued")
		}
	}
	got, err := d.Inspector().GetTaskInfo("deliver", brokenID)
	require.NoError(t, err)
	assert.Equal(t, placeholder, string(got.Payload))
	assert.NotContains(t, string(got.Payload), "do-not-show")

	var handled atomic.Int32
	var seen atomic.Value
	d.Server().Handle(queue.TaskTypeDeliver, func(_ context.Context, task driver.Task) error {
		handled.Add(1)
		seen.Store(string(task.Payload()))
		return nil
	})
	require.NoError(t, d.Server().Start())
	t.Cleanup(d.Server().Shutdown)

	eventually(t, 10*time.Second, "the broken job fails and the good one completes", func() bool {
		f, err1 := testRedis.Client.ZCard(ctx, "bull:deliver:failed").Result()
		c, err2 := testRedis.Client.ZCard(ctx, "bull:deliver:completed").Result()
		return err1 == nil && err2 == nil && f == 1 && c == 1
	})
	assert.Equal(t, int32(1), handled.Load(), "only the readable job is handed to the handler")
	assert.Equal(t, good, seen.Load())
	reason, err := testRedis.Client.HGet(ctx, brokenKey, "failedReason").Result()
	require.NoError(t, err)
	assert.Contains(t, reason, "unmarshal data")
	assert.Contains(t, reason, mkq.ErrUnrecoverable.Error(), "the reason tells the job was not retried")
	attempts, err := testRedis.Client.HGet(ctx, brokenKey, "atm").Result()
	require.NoError(t, err)
	assert.Equal(t, "1", attempts, "an unreadable job fails at once though it has attempts left")

	failed, err := d.Inspector().ListFailedTasks("deliver", 1, 10)
	require.NoError(t, err)
	require.Len(t, failed, 1)
	assert.Equal(t, placeholder, string(failed[0].Payload))
}
