package proxy

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/mediaproxy"
)

// captureSlog swaps the default logger for one writing to a buffer and
// restores it on cleanup.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// リモートの画像を取れなかったとき (404・502・504) に、ホストと種類の入った
// ログを 1 行残す (#3960)。アバターが消えたという報告を、後からホストごとに
// 数えて確かめるため。応答とキャッシュの扱いは変えない。
func TestHandle_RemoteFetchFailureIsLogged(t *testing.T) {
	const target = "https://media.remote.example/avatar/a.png"
	cases := []struct {
		name     string
		err      error
		fallback bool
		status   int
		cache    string
		reason   string
	}{
		{"remote 404", fmt.Errorf("%w (404)", mediaproxy.ErrRemoteNotFound), false, http.StatusNotFound, "max-age=86400", "not_found"},
		{"remote 410 with fallback", fmt.Errorf("%w (410)", mediaproxy.ErrRemoteNotFound), true, http.StatusOK, "max-age=300", "not_found"},
		{"fetch failed", fmt.Errorf("%w: dial tcp: connection refused", mediaproxy.ErrUpstreamUnavailable), false, http.StatusBadGateway, "max-age=300", "fetch_failed"},
		{"fetch failed with fallback", fmt.Errorf("%w: dial tcp: connection refused", mediaproxy.ErrUpstreamUnavailable), true, http.StatusOK, "max-age=300", "fetch_failed"},
		{"timeout", fmt.Errorf("%w: %w", mediaproxy.ErrUpstreamUnavailable, context.DeadlineExceeded), false, http.StatusGatewayTimeout, "max-age=300", "timeout"},
		{"remote body not usable", fmt.Errorf("%w (text/html)", mediaproxy.ErrRemoteNotUsable), false, http.StatusNotFound, "max-age=86400", "not_usable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureSlog(t)
			h, e := stubHandler(t, tc.err)
			path := "/proxy/image.webp?avatar=1&url=https%3A%2F%2Fmedia.remote.example%2Favatar%2Fa.png"
			if tc.fallback {
				path += "&fallback=1"
			}
			rec := doRequest(e, h, http.MethodGet, path, map[string]string{"User-Agent": "Mozilla/5.0"})

			assert.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.cache, rec.Header().Get("Cache-Control"))
			out := logs.String()
			assert.Equal(t, 1, strings.Count(out, "mediaproxy: remote fetch failed"), out)
			assert.Contains(t, out, "level=WARN")
			assert.Contains(t, out, "host=media.remote.example")
			assert.Contains(t, out, "reason="+tc.reason)
			assert.Contains(t, out, "mode=avatar")
			assert.Contains(t, out, "url="+target)
			assert.NotContains(t, out, "mediaproxy: proxy failed", "既存の 500 のログと重ねない")
		})
	}
}

// リモートの取得の失敗ではないものは、このログを出さない。404 はローカルの
// ファイルが無い・変換できない形式からも返り、離脱 (499) と遮断 (403) は
// リモートの障害ではない。
func TestHandle_NonRemoteFailureIsNotLoggedAsRemoteFetchFailure(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{"local not found", mediaproxy.ErrNotFound, http.StatusNotFound},
		{"client cancel during fetch", fmt.Errorf("%w: %w", mediaproxy.ErrUpstreamUnavailable, context.Canceled), statusClientClosedRequest},
		{"blocked target", fmt.Errorf("%w: private address", mediaproxy.ErrTargetBlocked), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureSlog(t)
			h, e := stubHandler(t, tc.err)
			rec := doRequest(e, h, http.MethodGet,
				"/proxy/image.webp?avatar=1&url=https%3A%2F%2Fmedia.remote.example%2Favatar%2Fa.png",
				map[string]string{"User-Agent": "Mozilla/5.0"})

			assert.Equal(t, tc.status, rec.Code)
			assert.NotContains(t, logs.String(), "mediaproxy: remote fetch failed")
		})
	}
}

// 本物の Service を通しても、リモートの 404 と、画像でない中身が同じログに
// なる。service が付ける印と handler が見る印がずれると、上の stub のテストは
// 両方とも緑のまま壊れうるので、つなぎ目をここで見る。
func TestHandle_RemoteFetchFailureIsLogged_ThroughService(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/challenge.png" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>checking your browser</html>"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()
	host, err := url.Parse(ts.URL)
	require.NoError(t, err)

	cfg := &config.Config{
		URL:              "https://example.com",
		MediaProxy:       "https://example.com/proxy",
		MediaProxySecret: []byte("test-secret"),
		UserAgent:        "Misskey/2026.5.4 (https://example.com)",
	}
	svc := mediaproxy.NewService(
		cfg.URL, cfg.UserAgent,
		&mockStorage{files: map[string][]byte{}},
		&mockAllowlist{allowed: map[string]bool{}},
		cfg.MediaProxySecret,
		testAllowedCIDRs,
	)
	handler := NewHandler(svc, cfg)

	for path, reason := range map[string]string{"/gone.png": "not_found", "/challenge.png": "not_usable"} {
		t.Run(reason, func(t *testing.T) {
			logs := captureSlog(t)
			target := ts.URL + path
			sig := mediaproxy.SignURL([]byte("test-secret"), target)
			req := httptest.NewRequest(http.MethodGet, "/proxy/image.webp?avatar=1&url="+url.QueryEscape(target)+"&sig="+sig, nil)
			req.Header.Set("User-Agent", "TestBrowser/1.0")
			rec := httptest.NewRecorder()
			_ = handler.Handle(echo.New().NewContext(req, rec))

			assert.Equal(t, http.StatusNotFound, rec.Code)
			assert.Equal(t, "max-age=86400", rec.Header().Get("Cache-Control"))
			out := logs.String()
			assert.Equal(t, 1, strings.Count(out, "mediaproxy: remote fetch failed"), out)
			assert.Contains(t, out, "reason="+reason)
			assert.Contains(t, out, "host="+host.Hostname())
		})
	}
}
