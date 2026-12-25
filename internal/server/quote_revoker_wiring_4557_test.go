package server

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

// TestQuoteRevokerQueuesDeliveries checks that the built blocking service
// revokes quote approvals through the queue (#4557). Without the queue the
// deliveries still go out, inside the block request, so nothing else notices.
func TestQuoteRevokerQueuesDeliveries(t *testing.T) {
	srv := newServerWithConfig(t, func(*config.Config) {})
	blocking := reflect.ValueOf(srv.builtCore).FieldByName("blockingService")
	require.True(t, blocking.IsValid() && !blocking.IsNil(), "coreParts.blockingService is missing")
	revoker := blocking.Elem().FieldByName("quoteRevoker")
	require.True(t, revoker.IsValid() && !revoker.IsNil(), "the blocking service has no quote revoker")
	jobs := revoker.Elem().Elem().FieldByName("jobs")
	require.True(t, jobs.IsValid(), "QuoteRevoker has no jobs field (renamed?)")
	assert.False(t, jobs.IsNil(), "QuoteRevoker.jobs is nil after the server is built")
}
