package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
	"github.com/elythia-network/elythia/plugin"
)

func browserDef(name string, b plugin.BrowserAllowances) plugin.Definition {
	return plugin.Definition{Name: name, APIVersion: plugin.APIVersion, Browser: b}
}

func TestNewPluginBrowserPolicy(t *testing.T) {
	defs := []plugin.Definition{
		browserDef("a", plugin.BrowserAllowances{ConnectAnyHTTPS: true}),
		browserDef("b", plugin.BrowserAllowances{WebAssembly: true}),
		browserDef("c", plugin.BrowserAllowances{Microphone: true}),
		browserDef("d", plugin.BrowserAllowances{}),
	}

	// 有効なプラグインの宣言を合わせる (設定が無いものは有効)
	all := newPluginBrowserPolicy(slog.New(slog.DiscardHandler), defs, nil)
	assert.Equal(t, plugin.BrowserAllowances{ConnectAnyHTTPS: true, WebAssembly: true, Microphone: true}, all.allow)
	assert.Equal(t, []string{"https:"}, all.cspConnect())
	assert.Equal(t, []string{"'wasm-unsafe-eval'"}, all.cspScript())

	// 無効にしたプラグインの分は緩めない
	off := map[string]any{"enabled": false}
	some := newPluginBrowserPolicy(slog.New(slog.DiscardHandler), defs, map[string]map[string]any{"a": off, "c": off})
	assert.Equal(t, plugin.BrowserAllowances{WebAssembly: true}, some.allow)
	assert.Nil(t, some.cspConnect())

	none := newPluginBrowserPolicy(slog.New(slog.DiscardHandler), defs, map[string]map[string]any{"a": off, "b": off, "c": off})
	assert.False(t, relaxesBrowser(none.allow))
	assert.Nil(t, none.cspConnect())
	assert.Nil(t, none.cspScript())
}

func TestBrowserAllowanceLabels(t *testing.T) {
	assert.Equal(t, []string{}, browserAllowanceLabels(plugin.BrowserAllowances{}))
	assert.Equal(t, []string{"connect-src https:", "script-src 'wasm-unsafe-eval'", "microphone=(self)"},
		browserAllowanceLabels(plugin.BrowserAllowances{ConnectAnyHTTPS: true, WebAssembly: true, Microphone: true}))
	assert.Equal(t, []string{"microphone=(self)"}, browserAllowanceLabels(plugin.BrowserAllowances{Microphone: true}))
}

// TestNewServer_PluginBrowserAllowances checks #4477 end to end: a plugin's
// declaration relaxes the CSP of the SPA shell (the plain shell and the
// permalink SSR shell) and the Permissions-Policy, only while the plugin is
// enabled, and never the embed shell.
func TestNewServer_PluginBrowserAllowances(t *testing.T) {
	db := serverIntegrationDB
	if db == nil {
		t.Skip("PostgreSQL unavailable")
	}
	t.Setenv(config.EnvOnlyServer, "1")
	t.Setenv(config.EnvOnlyQueue, "")
	t.Chdir(t.TempDir())
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, rc.Close()) })
	clients := &cache.RedisClients{Default: rc, Pubsub: rc, JobQueue: rc, Timelines: rc, Reactions: rc}
	port, err := strconv.Atoi(mr.Port())
	require.NoError(t, err)
	ro := config.RedisOptions{Host: mr.Host(), Port: port}

	const (
		userID   = "pbrowseruser4477"
		username = "pbrowser_user"
	)
	cleanupPluginAccountUsers(t, db, username)
	createLocalUser(t, db, userID, username, "pbrowsertoken477", "pbrowser-pass", false)

	def := browserDef("pbrowser", plugin.BrowserAllowances{ConnectAnyHTTPS: true, WebAssembly: true, Microphone: true})
	build := func(t *testing.T, enabled bool) func(path string) *httptest.ResponseRecorder {
		t.Helper()
		cfg := &config.Config{
			URL: "http://example.test", Host: "example.test", Hostname: "example.test",
			Scheme: "http", WsScheme: "ws", ID: "aidx", TestMode: true,
			MediaProxySecret:              []byte("test-secret"),
			FrontendContentSecurityPolicy: CSPModeEnforce,
			Redis:                         ro, RedisForPubsub: ro, RedisForJobQueue: ro, RedisForTimelines: ro, RedisForReactions: ro,
			Plugins: map[string]map[string]any{"pbrowser": {"enabled": enabled}},
		}
		srv, err := newServer(cfg, db, clients, []plugin.Definition{def}, noopStorage)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
		return func(path string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			srv.echo.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			return rec
		}
	}
	directive := func(csp, name string) string {
		for _, d := range strings.Split(csp, ";") {
			if d = strings.TrimSpace(d); strings.HasPrefix(d, name+" ") {
				return d
			}
		}
		return ""
	}

	t.Run("enabled", func(t *testing.T) {
		serve := build(t, true)

		for _, path := range []string{"/", "/@" + username} {
			rec := serve(path)
			require.Equal(t, http.StatusOK, rec.Code, path)
			csp := rec.Header().Get("Content-Security-Policy")
			require.NotEmpty(t, csp, path)
			assert.Contains(t, strings.Fields(directive(csp, "connect-src")), "https:", path)
			assert.Contains(t, strings.Fields(directive(csp, "script-src")), "'wasm-unsafe-eval'", path)
			assert.Contains(t, rec.Header().Get("Permissions-Policy"), "microphone=(self)", path)
		}
		// embed shell にはプラグインの画面が無いので緩めない (CSP も Permissions-Policy も)
		embed := serve("/embed/user-timeline/" + userID)
		csp := embed.Header().Get("Content-Security-Policy")
		require.NotEmpty(t, csp, "the embed shell sends a CSP (status %d)", embed.Code)
		assert.NotContains(t, strings.Fields(directive(csp, "connect-src")), "https:")
		assert.NotContains(t, csp, "wasm-unsafe-eval")
		assert.Contains(t, embed.Header().Get("Permissions-Policy"), "microphone=()")
	})

	t.Run("disabled", func(t *testing.T) {
		serve := build(t, false)

		for _, path := range []string{"/", "/@" + username} {
			rec := serve(path)
			require.Equal(t, http.StatusOK, rec.Code, path)
			csp := rec.Header().Get("Content-Security-Policy")
			require.NotEmpty(t, csp, path)
			assert.NotContains(t, strings.Fields(directive(csp, "connect-src")), "https:", path)
			assert.NotContains(t, csp, "wasm-unsafe-eval", path)
			assert.Contains(t, rec.Header().Get("Permissions-Policy"), "microphone=()", path)
		}
	})
}

// TestServerPluginInfos_Browser checks that the control panel lists what each
// plugin relaxes, as an empty list (not null) when it relaxes nothing, since
// the response declares the field non-nullable.
func TestServerPluginInfos_Browser(t *testing.T) {
	infos := serverPluginInfos([]plugin.Definition{
		browserDef("loose", plugin.BrowserAllowances{ConnectAnyHTTPS: true, Microphone: true}),
		browserDef("plain", plugin.BrowserAllowances{}),
	}, nil)
	require.Len(t, infos, 2)
	assert.Equal(t, []string{"connect-src https:", "microphone=(self)"}, infos[0].Browser)
	require.NotNil(t, infos[1].Browser)
	assert.Empty(t, infos[1].Browser)
}

func TestRelaxesBrowser(t *testing.T) {
	assert.False(t, relaxesBrowser(plugin.BrowserAllowances{}))
	for _, b := range []plugin.BrowserAllowances{{ConnectAnyHTTPS: true}, {WebAssembly: true}, {Microphone: true}} {
		assert.True(t, relaxesBrowser(b), "%+v", b)
	}
}

// TestNewPluginBrowserPolicy_Logs checks that the startup log names each
// enabled plugin that relaxes the browser policy, and only those.
func TestNewPluginBrowserPolicy_Logs(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	newPluginBrowserPolicy(logger, []plugin.Definition{
		browserDef("loose", plugin.BrowserAllowances{Microphone: true}),
		browserDef("off", plugin.BrowserAllowances{ConnectAnyHTTPS: true}),
		browserDef("plain", plugin.BrowserAllowances{}),
	}, map[string]map[string]any{"off": {"enabled": false}})
	out := logs.String()
	assert.Contains(t, out, `msg="plugin relaxes the browser policy" plugin=loose allows="[microphone=(self)]"`)
	assert.NotContains(t, out, "plugin=off")
	assert.NotContains(t, out, "plugin=plain")
	assert.Equal(t, 1, strings.Count(out, "\n"))
}
