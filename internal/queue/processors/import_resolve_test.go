package processors_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

type fakeImportResolver struct {
	got []transfer.ResolveRequest
	err error
}

func (f *fakeImportResolver) ResolveAndApply(_ context.Context, req transfer.ResolveRequest) error {
	f.got = append(f.got, req)
	return f.err
}

func importResolveTask(t *testing.T, p queue.ImportResolvePayload) driver.Task {
	t.Helper()
	return queue.NewImportResolveTask(p)
}

func TestImportResolveProcessor_PassesThePayload(t *testing.T) {
	r := &fakeImportResolver{}
	p := processors.NewImportResolveProcessor(r)
	task := importResolveTask(t, queue.ImportResolvePayload{
		UserID: "alice", Type: transfer.ImportUserLists, Username: "dave", Host: "remote.example",
		ListID: "list1", WithReplies: true,
	})
	require.NoError(t, p.Handle(context.Background(), task))
	assert.Equal(t, []transfer.ResolveRequest{{
		UserID: "alice", Type: transfer.ImportUserLists, Username: "dave", Host: "remote.example",
		ListID: "list1", WithReplies: true,
	}}, r.got)
}

func TestImportResolveProcessor_RetriesOnlyTransientFailures(t *testing.T) {
	task := importResolveTask(t, queue.ImportResolvePayload{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "remote.example"})

	permanent := processors.NewImportResolveProcessor(&fakeImportResolver{err: fmt.Errorf("gone: %w", transfer.ErrPermanent)})
	assert.ErrorIs(t, permanent.Handle(context.Background(), task), driver.ErrSkipRetry)

	transient := processors.NewImportResolveProcessor(&fakeImportResolver{err: errors.New("dial tcp: i/o timeout")})
	err := transient.Handle(context.Background(), task)
	require.Error(t, err)
	assert.NotErrorIs(t, err, driver.ErrSkipRetry)
}

func TestImportResolveProcessor_BadInput(t *testing.T) {
	bad := driver.RawTask{TypeName: queue.TaskTypeImportResolve, Body: []byte("{")}
	assert.ErrorIs(t, processors.NewImportResolveProcessor(&fakeImportResolver{}).Handle(context.Background(), bad), driver.ErrSkipRetry)
	assert.ErrorIs(t, processors.NewImportResolveProcessor(nil).Handle(context.Background(), bad), driver.ErrSkipRetry)
}

func TestImportResolveProcessor_PutsBackWithoutAnAttempt(t *testing.T) {
	until := time.Now().Add(7 * time.Minute)
	r := &fakeImportResolver{err: &transfer.HostBackoffError{Host: "slow.example", Until: until}}
	task := importResolveTask(t, queue.ImportResolvePayload{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "slow.example"})
	err := processors.NewImportResolveProcessor(r).Handle(context.Background(), task)
	var delay *driver.DelayError
	require.ErrorAs(t, err, &delay)
	assert.NotErrorIs(t, err, driver.ErrSkipRetry)
	assert.GreaterOrEqual(t, delay.Delay, 6*time.Minute)
	assert.LessOrEqual(t, delay.Delay, 8*time.Minute)
}

func TestImportResolveProcessor_PassesQueuedAt(t *testing.T) {
	r := &fakeImportResolver{}
	at := time.UnixMilli(time.Now().Add(-time.Hour).UnixMilli())
	task := importResolveTask(t, queue.ImportResolvePayload{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "remote.example", QueuedAt: at.UnixMilli()})
	require.NoError(t, processors.NewImportResolveProcessor(r).Handle(context.Background(), task))
	require.Len(t, r.got, 1)
	assert.True(t, at.Equal(r.got[0].QueuedAt))

	r.got = nil
	task = importResolveTask(t, queue.ImportResolvePayload{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "remote.example"})
	require.NoError(t, processors.NewImportResolveProcessor(r).Handle(context.Background(), task))
	assert.True(t, r.got[0].QueuedAt.IsZero())
}
