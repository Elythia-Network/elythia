package plugin_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/plugin"
)

type requestWithoutCaller struct{ plugin.Request }

type requestWithCaller struct {
	plugin.Request
	name string
	ok   bool
}

func (r *requestWithCaller) InternalCaller() (string, bool) { return r.name, r.ok }

func TestInternalCaller(t *testing.T) {
	tests := []struct {
		name     string
		req      plugin.Request
		wantName string
		wantOK   bool
	}{
		{name: "reports the caller", req: &requestWithCaller{name: "a", ok: true}, wantName: "a", wantOK: true},
		{name: "request without the extension", req: &requestWithoutCaller{}},
		{name: "nil request", req: nil},
		// 拡張が ok=true でも、空の名前は呼び出し元として扱わない。
		{name: "empty name is not a caller", req: &requestWithCaller{ok: true}},
		{name: "name without ok is dropped", req: &requestWithCaller{name: "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, ok := plugin.InternalCaller(tt.req)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}
