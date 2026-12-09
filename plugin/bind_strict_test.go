package plugin_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/plugin"
)

// strictOnlyRequest implements only BindStrict. Any other method panics
// through the nil embedded interface, so the test also proves that
// plugin.BindStrict does not fall back to Bind.
type strictOnlyRequest struct {
	plugin.Request
	got any
	err error
}

func (r *strictOnlyRequest) BindStrict(v any) error {
	r.got = v
	return r.err
}

// The function form hands the same target to Request.BindStrict and returns
// its error unchanged.
func TestBindStrict_DelegatesToRequest(t *testing.T) {
	sentinel := errors.New("rejected")
	req := &strictOnlyRequest{err: sentinel}
	var v struct{ Value string }

	err := plugin.BindStrict(req, &v)

	require.Same(t, sentinel, err, "the error must come back unwrapped")
	assert.Same(t, &v, req.got)
}
