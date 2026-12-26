package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

// /static-assets and /client-assets are cached for 7 days like upstream, and
// their errors are not. The routes are the ones the server registers, behind
// the global gzip middleware.
func TestStaticAndClientAssets_CacheControl(t *testing.T) {
	staticDir, clientDir := t.TempDir(), t.TempDir()
	t.Setenv("MISSKEY_STATIC_DIR", staticDir)
	t.Setenv("MISSKEY_CLIENT_ASSETS_DIR", clientDir)
	for _, dir := range []string{staticDir, clientDir} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "x.js"), []byte(strings.Repeat("x();", 1000)), 0o644))
	}
	e := echo.New()
	e.Use(gzipMiddleware())
	(&Server{echo: e, config: &config.Config{URL: "https://example.com"}}).wireFrontendRoutes(frontendRoutesDeps{
		frontend: func(*echo.Context) error { return echo.ErrNotFound },
	})

	get := func(target string, header map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	for _, prefix := range []string{"/static-assets", "/client-assets"} {
		t.Run(prefix, func(t *testing.T) {
			const want = "public, max-age=604800"
			rec := get(prefix+"/x.js", nil)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, want, rec.Header().Get(echo.HeaderCacheControl))

			lastModified := rec.Header().Get(echo.HeaderLastModified)
			require.NotEmpty(t, lastModified)
			rec = get(prefix+"/x.js", map[string]string{echo.HeaderIfModifiedSince: lastModified})
			require.Equal(t, http.StatusNotModified, rec.Code)
			assert.Equal(t, want, rec.Header().Get(echo.HeaderCacheControl))

			rec = get(prefix+"/x.js", map[string]string{echo.HeaderAcceptEncoding: "gzip"})
			require.Equal(t, "gzip", rec.Result().Header.Get(echo.HeaderContentEncoding))
			assert.Equal(t, want, rec.Result().Header.Get(echo.HeaderCacheControl))

			for target, code := range map[string]int{
				prefix + "/missing.js": http.StatusNotFound,
				prefix + "/sub":        http.StatusMovedPermanently,
			} {
				rec = get(target, nil)
				require.Equal(t, code, rec.Code, target)
				assert.Empty(t, rec.Header().Get(echo.HeaderCacheControl), target)
			}
		})
	}
}
