package paramschema

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRemovedAheadOfUpstream checks removedAheadOfUpstream: every entry is
// still an upstream endpoint of the golden (drop it once the golden no
// longer has it), and Effective leaves it out.
func TestRemovedAheadOfUpstream(t *testing.T) {
	up, err := Upstream()
	require.NoError(t, err)
	eff, err := Effective()
	require.NoError(t, err)
	require.NotEmpty(t, removedAheadOfUpstream)
	for _, name := range removedAheadOfUpstream {
		_, inGolden := up[name]
		assert.True(t, inGolden, "%s is no longer in the upstream golden; remove it from removedAheadOfUpstream", name)
		_, inEffective := eff[name]
		assert.False(t, inEffective, "%s is removed ahead of upstream but still in Effective", name)
	}
}
