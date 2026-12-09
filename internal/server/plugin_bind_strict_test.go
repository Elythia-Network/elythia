package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/plugin"
)

// The host implementation of plugin.Request.BindStrict must reject what
// plugintest's fake rejects, so a plugin that passes its tests does not
// accept a looser body in production.
func TestPluginRequest_BindStrict(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		err  string
	}{
		{"valid", `{"value":"ok"}`, ""},
		{"access token from the frontend", `{"i":"tok","value":"ok"}`, ""},
		{"unknown field next to the access token", `{"i":"tok","unexpected":true}`, "unknown field"},
		{"trailing whitespace", "{\"value\":\"ok\"} \n\t", ""},
		{"empty", "", "リクエストボディが空です"},
		{"unknown field", `{"unexpected":true}`, "unknown field"},
		{"malformed", `{"value":`, "unexpected EOF"},
		{"wrong type", `{"value":1}`, "cannot unmarshal"},
		{"trailing value", `{"value":"ok"} {}`, "trailing JSON value"},
		{"trailing malformed", `{"value":"ok"} !`, "invalid character"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := echo.New().NewContext(httptest.NewRequest("POST", "/", strings.NewReader(tt.body)), httptest.NewRecorder())
			var req plugin.Request = &pluginRequest{c: c}
			var got struct {
				Value string `json:"value"`
			}
			err := plugin.BindStrict(req, &got)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "ok", got.Value)
		})
	}
}
