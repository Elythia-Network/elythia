package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	echomw "github.com/labstack/echo/v5/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

// **アクセスログに credential を出さない。**
//
// request URI は query を含むので、素で出すと `?i=<token>` の形で**有効な token**が
// ログファイルに残る。`redact.URI` でそこだけ伏せている。**この配線を固定する
// テストが長らく 1 つも無く**、`LoggerWithConfig` (SA1019) から
// `RequestLoggerWithConfig` へ移すときに黙って壊せる状態だった。形ではなく
// **出力そのもの**を見るのはそのため。
//
// 変異検証: `LogValuesFunc` の `redact.URI(v.URI)` を素の `v.URI` に戻すと token が
// そのまま出て落ちる。`redact.Placeholder` にすると今度は `limit=10` まで消えて落ちる
// (伏せすぎも検出する)。**書式の golden も置いてある** — `LoggerWithConfig` からの移行で
// 「出力は完全に同じ」と主張している以上、区切り・status・末尾の改行が動いたら落ちる
// 必要がある (レビューで `LogStatus` を外す変異が素通りした)。
func TestAccessLogConfig_RedactsToken(t *testing.T) {
	var buf bytes.Buffer

	e := echo.New()
	e.Use(echomw.RequestLoggerWithConfig(accessLogConfig(&buf, nil)))
	e.GET("/api/notes/timeline", func(c *echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/notes/timeline?i=SECRET-TOKEN-VALUE&limit=10", nil)
	e.ServeHTTP(httptest.NewRecorder(), req)

	line := buf.String()
	assert.NotContains(t, line, "SECRET-TOKEN-VALUE",
		"token がアクセスログに残っている。LogValuesFunc の redact.URI が外れた")
	assert.Contains(t, line, "limit=10",
		"秘密でないパラメータまで消している。redact が広すぎる")
	assert.Contains(t, line, "/api/notes/timeline", "パス自体は残すこと")
	assert.Contains(t, line, "GET", "メソッドを残すこと")

	// **1 行の書式を固定する。** 旧 `LoggerWithConfig` の
	// `${time_rfc3339} ${method} ${custom} ${status} ${latency_human}` と同じ並び。
	// latency は実行ごとに変わるので `\S+` で受ける。
	assert.Regexp(t,
		`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]\d{2}:\d{2}) `+
			`GET /api/notes/timeline\?i=REDACTED&limit=10 200 \S+\n$`,
		line, "アクセスログ 1 行の書式が変わった")
}

func serveForAccessLog(t *testing.T, opts *config.LoggingOptions, paths ...string) string {
	t.Helper()
	var buf bytes.Buffer
	e := echo.New()
	e.Use(echomw.RequestLoggerWithConfig(accessLogConfig(&buf, opts)))
	e.GET("/ok", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
	e.GET("/moved", func(c *echo.Context) error { return c.Redirect(http.StatusFound, "/ok") })
	e.GET("/fail", func(c *echo.Context) error { return c.NoContent(http.StatusServiceUnavailable) })
	for _, p := range paths {
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
	}
	return buf.String()
}

// #3089: logging.access.statusClasses で書く応答を絞る。書かないときは全部書く。
func TestAccessLogConfig_StatusClasses(t *testing.T) {
	paths := []string{"/ok", "/moved", "/missing", "/fail"}
	count := func(out string) int { return strings.Count(out, "\n") }

	assert.Equal(t, 4, count(serveForAccessLog(t, nil, paths...)))
	assert.Equal(t, 4, count(serveForAccessLog(t, &config.LoggingOptions{Level: "error"}, paths...)),
		"logging.level must not filter the access log")
	assert.Empty(t, serveForAccessLog(t, &config.LoggingOptions{Access: &config.AccessLogOptions{}}, paths...))

	out := serveForAccessLog(t, &config.LoggingOptions{Access: &config.AccessLogOptions{StatusClasses: []string{"4xx", "5xx"}}}, paths...)
	assert.Equal(t, 2, count(out), out)
	assert.Contains(t, out, "/missing 404")
	assert.Contains(t, out, "/fail 503")
}

// #3089: logging.format: json なら 1 行 1 件の JSON で書く。URI の秘密は伏せる。
func TestAccessLogConfig_JSON(t *testing.T) {
	out := serveForAccessLog(t, &config.LoggingOptions{Format: "json"}, "/ok?i=SECRET-TOKEN-VALUE&limit=10")
	assert.NotContains(t, out, "SECRET-TOKEN-VALUE")
	require.True(t, strings.HasSuffix(out, "}\n"), out)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "access", got["type"])
	assert.Equal(t, "GET", got["method"])
	assert.Equal(t, "/ok?i=REDACTED&limit=10", got["uri"])
	assert.InDelta(t, 200, got["statusCode"], 0)
	assert.Contains(t, got, "durationMs")
	ts, ok := got["timestamp"].(string)
	require.True(t, ok)
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`, ts, "the form of toISOString")
	_, err := time.Parse(time.RFC3339Nano, ts)
	assert.NoError(t, err)
}

// newServer が使う accessLogMiddleware は、cfg の logging を読み、handler の
// エラーを上位へ返さない。
func TestAccessLogMiddleware_ReadsTheConfigAndSwallowsErrors(t *testing.T) {
	var buf bytes.Buffer
	cfg := &config.Config{Logging: &config.LoggingOptions{
		Format: "json",
		Access: &config.AccessLogOptions{StatusClasses: []string{"5xx"}},
	}}
	mw := accessLogMiddleware(&buf, cfg)
	failing := mw(func(*echo.Context) error { return echo.NewHTTPError(http.StatusBadGateway, "x") })
	ok := mw(func(c *echo.Context) error { return c.NoContent(http.StatusOK) })

	e := echo.New()
	for _, h := range []echo.HandlerFunc{failing, ok} {
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/x", nil), rec)
		assert.NoError(t, h(c))
	}
	out := buf.String()
	assert.Equal(t, 1, strings.Count(out, "\n"), out)
	assert.Contains(t, out, `"statusCode":502`)
}
