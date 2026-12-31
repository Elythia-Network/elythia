package server

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

// TestImporterResolvesRemoteUsers checks that the built importer can bring
// in remote users that are not in the database (#4426). Without the resolver
// or the queue the rows are skipped silently, which is the bug this wiring
// fixes, so a nil here would look like success everywhere else.
func TestImporterResolvesRemoteUsers(t *testing.T) {
	srv := newServerWithConfig(t, func(*config.Config) {})
	proc := reflect.ValueOf(srv.builtRouteParts).FieldByName("importResolveProcessor")
	require.True(t, proc.IsValid() && !proc.IsNil(), "routeParts.importResolveProcessor is missing")
	resolver := proc.Elem().FieldByName("resolver")
	require.True(t, resolver.IsValid() && !resolver.IsNil(), "the import-resolve processor has no importer")
	deps := resolver.Elem().Elem().FieldByName("deps")
	require.True(t, deps.IsValid(), "transfer.Importer has no deps field (renamed?)")
	for _, name := range []string{"Resolver", "ResolveQueue", "ListProxyFollow", "ListEvents", "Policies"} {
		f := deps.FieldByName(name)
		require.True(t, f.IsValid(), "ImporterDeps has no %s field (renamed?)", name)
		assert.False(t, f.IsNil(), "ImporterDeps.%s is nil after the server is built", name)
	}
}
