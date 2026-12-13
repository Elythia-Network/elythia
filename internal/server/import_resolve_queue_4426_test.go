package server

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	coretransfer "github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/queue"
)

func TestPolicyReaderOfNil(t *testing.T) {
	// assert.Nil は型付きの nil も nil とみなすので、interface を == で比べる。
	assert.True(t, policyReaderOf(nil) == nil, "a nil role service must stay a nil interface")
}

func TestImportResolvePayload(t *testing.T) {
	at := time.UnixMilli(1_700_000_000_123)
	got := importResolvePayload(coretransfer.ResolveRequest{
		UserID: "u1", Type: coretransfer.ImportUserLists, Username: "dave", Host: "remote.example",
		ListID: "l1", WithReplies: true, QueuedAt: at,
	})
	assert.Equal(t, queue.ImportResolvePayload{
		UserID: "u1", Type: coretransfer.ImportUserLists, Username: "dave", Host: "remote.example",
		ListID: "l1", WithReplies: true, QueuedAt: 1_700_000_000_123,
	}, got)
	assert.Zero(t, importResolvePayload(coretransfer.ResolveRequest{}).QueuedAt)
}

func TestImportResolveQueueWithoutClient(t *testing.T) {
	assert.Error(t, importResolveQueue{}.EnqueueImportResolve(coretransfer.ResolveRequest{}))
}
