package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type internalCallerReply struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

// whoRoute answers which plugin called it in-process.
func whoRoute(req plugin.Request) (any, error) {
	name, ok := plugin.InternalCaller(req)
	return internalCallerReply{Name: name, OK: ok}, nil
}

// setupInternalCallerPlugins wires three plugins through setupPlugins:
// "a" only keeps its API, "b" answers who called it and relays to "c" with the
// context it received, and "c" answers who called it.
func setupInternalCallerPlugins(t *testing.T) (*Server, plugin.API) {
	t.Helper()
	s, api := newPluginTestServer(config.RoleServer)
	var aAPI plugin.API
	a := pluginDef("a", func(ctx plugin.Context, _ plugin.Router) error {
		aAPI = ctx.API()
		return nil
	}, nil)
	b := pluginDef("b", func(ctx plugin.Context, r plugin.Router) error {
		r.POST("/who", whoRoute)
		r.POST("/relay", func(req plugin.Request) (any, error) {
			raw, err := ctx.API().Anonymous().Call(req.Context(), "plugin/c/who", nil)
			if err != nil {
				return nil, err
			}
			return raw, nil
		})
		return nil
	}, nil)
	c := pluginDef("c", func(_ plugin.Context, r plugin.Router) error {
		r.POST("/who", whoRoute)
		return nil
	}, nil)
	require.NoError(t, s.setupPlugins(api, []plugin.Definition{a, b, c}, noopStorage))
	require.NotNil(t, aAPI)
	return s, aAPI
}

func callWho(t *testing.T, caller plugin.Caller, endpoint string) internalCallerReply {
	t.Helper()
	raw, err := caller.Call(context.Background(), endpoint, nil)
	require.NoError(t, err)
	var got internalCallerReply
	require.NoError(t, json.Unmarshal(raw, &got))
	return got
}

// プロセス内から呼んだプラグインの名前が、呼ばれたルートに届くこと (#4398)。
// 名前は setupPlugins がプラグインごとに固定する。
func TestPluginInternalCaller_RouteSeesCallingPlugin(t *testing.T) {
	_, aAPI := setupInternalCallerPlugins(t)

	got := callWho(t, aAPI.Anonymous(), "plugin/b/who")
	assert.Equal(t, internalCallerReply{Name: "a", OK: true}, got)
}

// 受けたリクエストの context のまま次を呼んでも、届く名前は直前に呼んだ
// プラグインのものになること。古い印が残ると、Cからは A が呼んだように見える。
func TestPluginInternalCaller_ChainedCallReportsImmediateCaller(t *testing.T) {
	_, aAPI := setupInternalCallerPlugins(t)

	got := callWho(t, aAPI.Anonymous(), "plugin/b/relay")
	assert.Equal(t, internalCallerReply{Name: "b", OK: true}, got)
}

// 本体自身のプロセス内の呼び出し (名前の無い pluginAPI。router.go の
// profile updater と同じ形) は、どのプラグインとしても見えないこと。
func TestPluginInternalCaller_HostCallHasNoCaller(t *testing.T) {
	s, _ := setupInternalCallerPlugins(t)

	host := &pluginAPI{echo: s.echo, host: requestHostFor(s.config.URL)}
	got := callWho(t, host.Anonymous(), "plugin/b/who")
	assert.Equal(t, internalCallerReply{}, got)
}

// 外から来たリクエストは、印に見せかけたヘッダーを付けても名前を名乗れないこと。
// RemoteAddr もプロセス内の呼び出しと同じ値にしておく。
func TestPluginInternalCaller_ExternalRequestCannotClaimCaller(t *testing.T) {
	s, _ := setupInternalCallerPlugins(t)

	req := httptest.NewRequest(http.MethodPost, "/api/plugin/b/who", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:0"
	for _, h := range []string{"X-Internal-Call", "X-Internal-Caller", "X-Plugin", "X-Plugin-Caller", "X-Elythia-Plugin"} {
		req.Header.Set(h, "a")
	}
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got internalCallerReply
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, internalCallerReply{}, got)
}
