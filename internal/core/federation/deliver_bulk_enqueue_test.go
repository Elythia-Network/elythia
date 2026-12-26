package federation_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bulkEnqueuer records EnqueueDelivers calls. failAt fails that payload.
type bulkEnqueuer struct {
	stubEnqueuer
	bulks  [][]string
	failAt int
	fail   error
}

func (e *bulkEnqueuer) EnqueueDelivers(payloads []queue.DeliverPayload, _ ...driver.EnqueueOption) (int, error) {
	inboxes := make([]string, len(payloads))
	for i, p := range payloads {
		inboxes[i] = p.Inbox
	}
	e.bulks = append(e.bulks, inboxes)
	return e.failAt, e.fail
}

func newBulkDeliverService(t *testing.T, enq queue.Enqueuer) *federation.DeliverService {
	t.Helper()
	userRepo := testutil.NewMockUserRepository()
	keypairRepo := testutil.NewMockUserKeypairRepository()
	svc := federation.NewDeliverService(enq, userRepo, testutil.NewMockFollowingRepository(), keypairRepo, activitypub.NewURLBuilder("https://example.com"), nil)
	installLocalSigner(t, userRepo, keypairRepo)
	return svc
}

func manyInboxes(n int) []string {
	inboxes := make([]string, 0, n)
	for i := range n {
		inboxes = append(inboxes, fmt.Sprintf("https://remote%d.example/inbox", i))
	}
	return inboxes
}

// A delivery to several inboxes is enqueued at once, each inbox one time
// (#4585).
func TestDeliverActivity_EnqueuesManyInboxesAtOnce(t *testing.T) {
	enq := &bulkEnqueuer{}
	svc := newBulkDeliverService(t, enq)
	inboxes := manyInboxes(200)
	withDup := append(append([]string(nil), inboxes...), inboxes[:50]...)

	require.NoError(t, svc.DeliverActivity("alice", []byte(`{"type":"Create"}`), withDup))
	require.Len(t, enq.bulks, 1)
	assert.ElementsMatch(t, inboxes, enq.bulks[0])
	assert.Empty(t, enq.calls)

	// 1 件なら、まとめる口を通さない。
	require.NoError(t, svc.DeliverActivity("alice", []byte(`{"type":"Create"}`), inboxes[:1]))
	assert.Len(t, enq.bulks, 1)
	assert.Len(t, enq.calls, 1)
}

// The error names the inbox that failed.
func TestDeliverActivity_BulkFailureNamesTheInbox(t *testing.T) {
	enq := &bulkEnqueuer{failAt: 2, fail: errors.New("redis down")}
	svc := newBulkDeliverService(t, enq)

	err := svc.DeliverActivity("alice", []byte(`{"type":"Create"}`), manyInboxes(5))

	require.ErrorIs(t, err, enq.fail)
	require.Len(t, enq.bulks, 1)
	assert.ErrorContains(t, err, "enqueue deliver to "+enq.bulks[0][2])
}

// An Enqueuer that cannot enqueue in bulk gets the jobs one by one, and a
// failure stops the rest.
func TestDeliverActivity_WithoutBulkStopsOnFailure(t *testing.T) {
	inboxes := manyInboxes(5)
	enq := &failInboxEnqueuer{fail: inboxes[2]}
	svc := newBulkDeliverService(t, enq)

	err := svc.DeliverActivity("alice", []byte(`{"type":"Create"}`), inboxes)

	require.ErrorContains(t, err, "enqueue deliver to "+inboxes[2])
	assert.Len(t, enq.calls, 2)
}
