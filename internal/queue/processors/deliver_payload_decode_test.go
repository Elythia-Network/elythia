package processors_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

// **途中で切れた payload は送らない** (#4274)。本文を読み直さずに切り出すように
// しても、切れた job は decode の失敗として再試行せずに捨て、相手へは何も送らない。
func TestDeliverProcessor_TruncatedPayloadIsNotSent(t *testing.T) {
	payload := makePayload(t)
	payload.Body = []byte(`{"type":"Create","object":{"content":"今日は晴れ"}}`)
	full, err := payload.MarshalCompactJSON()
	require.NoError(t, err)

	handle := func(b []byte) (*stubSigner, error) {
		signer := &stubSigner{resp: okResponse(http.StatusOK)}
		p := processors.NewDeliverProcessor(signer, nil, nil, nil, nil, nil)
		return signer, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeDeliver, Body: b})
	}
	signer, err := handle(full)
	require.NoError(t, err)
	require.Equal(t, string(payload.Body), string(signer.gotBody), "the whole payload is sent as is")

	for _, cut := range []int{len(full) - 1, len(full) - 2, len(full) / 2} {
		signer, err := handle(full[:cut])
		assert.ErrorIs(t, err, driver.ErrSkipRetry, "cut at %d", cut)
		assert.Empty(t, signer.gotURL, "a truncated payload (cut at %d) is not sent", cut)
	}
}
