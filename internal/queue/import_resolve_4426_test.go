package queue_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// TestEnqueueImportResolve_Options queues the import-resolve job (#4426) on
// relationship with a retry delay that starts at 5 minutes, so a remote
// server that is down for a while does not use up the retries.
func TestEnqueueImportResolve_Options(t *testing.T) {
	c, rc := newRecordingClient(nil)
	in := queue.ImportResolvePayload{UserID: "u1", Type: "user-lists", Username: "dave", Host: "remote.example", ListID: "l1", WithReplies: true}
	require.NoError(t, c.EnqueueImportResolve(in))
	require.Len(t, rc.enqueued, 1)
	got := rc.enqueued[0]
	assert.Equal(t, queue.TaskTypeImportResolve, got.taskType)
	assert.Equal(t, queue.RelationshipQueueName, got.opts.Queue)
	assert.True(t, got.opts.MaxRetrySet)
	assert.Equal(t, 3, got.opts.MaxRetry)
	assert.Equal(t, driver.BackoffExponential, got.opts.BackoffType)
	assert.Equal(t, 5*time.Minute, got.opts.BackoffDelay)

	var out queue.ImportResolvePayload
	require.NoError(t, json.Unmarshal(got.payload, &out))
	assert.Equal(t, in, out)
	decoded, err := queue.DecodeImportResolvePayload(got.payload)
	require.NoError(t, err)
	assert.Equal(t, in, decoded)
	_, err = queue.DecodeImportResolvePayload([]byte("{"))
	assert.Error(t, err)
}
