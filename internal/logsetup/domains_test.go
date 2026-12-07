package logsetup

import (
	"bytes"
	"context"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

func TestPackageName(t *testing.T) {
	cases := map[string]string{
		"github.com/elythia-network/elythia/internal/queue/processors.(*Deliver).Process.func1": "queue.processors",
		"github.com/elythia-network/elythia/internal/activitypub.Sign":                          "activitypub",
		"github.com/elythia-network/elythia/plugin.(*Base).Init":                                "plugin",
		"github.com/elythia-network/elythia.F":                                                  "",
		"github.com/elythia-network/elythia/internal/x.F[go.shape.*github.com/y/z.T]":           "x",
		"github.com/elythia-network/elythia/internal/x.(*T[...]).M":                             "x",
		"github.com/elythia-network/elythia-plugin-status.(*P).Init":                            "github.com.elythia-network.elythia-plugin-status",
		"net/http.(*conn).serve": "net.http",
		// main パッケージ (cmd/elythia) の関数名は、実行時には main.F になる。
		"main.main": "main",
		"":          "",
	}
	for in, want := range cases {
		assert.Equal(t, want, packageName(in), in)
	}
}

func TestLoggerName(t *testing.T) {
	assert.Empty(t, LoggerName(0))
	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	assert.Equal(t, "logsetup", LoggerName(pcs[0]))
}

// 実際の slog.Logger の呼び出し元 (このテストのパッケージ logsetup) で絞る。
func TestNew_DomainsByCaller(t *testing.T) {
	cases := []struct {
		name    string
		opts    *config.LoggingOptions
		written []string
	}{
		{"lower than global", &config.LoggingOptions{Level: "warn", Domains: map[string]any{"logsetup": "debug"}}, []string{"d", "i", "w"}},
		{"higher than global", &config.LoggingOptions{Level: "debug", Domains: map[string]any{"logsetup": "warn"}}, []string{"w"}},
		{"off", &config.LoggingOptions{Domains: map[string]any{"logsetup": "off"}}, nil},
		{"global off", &config.LoggingOptions{Level: "off", Domains: map[string]any{"logsetup": "info"}}, []string{"i", "w"}},
		{"other domain", &config.LoggingOptions{Level: "warn", Domains: map[string]any{"queue": "debug"}}, []string{"w"}},
		{"prefix without dot", &config.LoggingOptions{Level: "warn", Domains: map[string]any{"logset": "debug"}}, []string{"w"}},
		{"child of the caller", &config.LoggingOptions{Level: "warn", Domains: map[string]any{"logsetup.x": "debug"}}, []string{"w"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := New(&buf, tt.opts)
			logger.Debug("d")
			logger.Info("i")
			logger.Warn("w")
			var got []string
			for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
				if _, msg, ok := strings.Cut(line, "msg="); ok {
					got = append(got, msg)
				}
			}
			assert.Equal(t, tt.written, got)
		})
	}
}

// ほかのパッケージの名前は、PC ごとの閾値の表に入れて確かめる。
func TestDomainHandler_LongestMatchWins(t *testing.T) {
	var buf bytes.Buffer
	h := Handler(&buf, &config.LoggingOptions{Level: "info", Domains: map[string]any{
		"queue":           "error",
		"queue.deliver":   "debug",
		"queue.deliver.x": "off",
		"db":              "warn",
	}})
	dh, ok := h.(*domainHandler)
	require.True(t, ok, "%T", h)
	names := map[uintptr]string{1: "queue", 2: "queue.deliver", 3: "queue.deliver.x", 4: "queue.deliverx", 5: "queue.deliver.y.z", 6: "db", 7: "dbx", 8: ""}
	// 名前から閾値を決めて、PC ごとの表に入れる (実際の PC はこのパッケージを指すため)。
	for pc, name := range names {
		dh.byPC.Store(pc, dh.thresholdForName(name))
	}
	ctx := context.Background()
	write := func(pc uintptr, level slog.Level) bool {
		buf.Reset()
		if h.Enabled(ctx, level) {
			require.NoError(t, h.Handle(ctx, slog.NewRecord(time.Now(), level, "m", pc)))
		}
		return buf.Len() > 0
	}
	cases := []struct {
		pc    uintptr
		level slog.Level
		want  bool
	}{
		{1, slog.LevelWarn, false},
		{1, slog.LevelError, true},
		{2, slog.LevelDebug, true},
		{3, config.LevelFatal, false},
		{4, slog.LevelWarn, false}, // queue.deliverx は queue に当たる
		{4, slog.LevelError, true},
		{5, slog.LevelDebug, true}, // queue.deliver.y.z は queue.deliver に当たる
		{6, slog.LevelInfo, false},
		{6, slog.LevelWarn, true},
		{7, slog.LevelInfo, true}, // dbx は全体 (info)
		{7, slog.LevelDebug, false},
		{8, slog.LevelInfo, true},
		{8, slog.LevelDebug, false},
	}
	for _, tt := range cases {
		assert.Equal(t, tt.want, write(tt.pc, tt.level), "%s at %v", names[tt.pc], tt.level)
	}
}

func TestDomainHandler_KeepsAttrsAndGroups(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(Handler(&buf, &config.LoggingOptions{Format: "json", Level: "warn", Domains: map[string]any{"logsetup": "debug"}}))
	logger.With("a", 1).WithGroup("g").Debug("m", "b", 2)
	assert.JSONEq(t, `{"level":"DEBUG","msg":"m","a":1,"g":{"b":2}}`, dropTime(t, buf.String()))
	buf.Reset()
	logger.With("a", 1).Info("hidden")
	logger.With("a", 1).Warn("shown")
	assert.Contains(t, buf.String(), `"msg":"shown"`)
	// queue が debug でも、logsetup の記録は全体の warn で絞る。
	buf.Reset()
	other := slog.New(Handler(&buf, &config.LoggingOptions{Level: "warn", Domains: map[string]any{"queue": "debug"}}))
	other.With("a", 1).WithGroup("g").Debug("hidden")
	assert.Empty(t, buf.String())
}

func dropTime(t *testing.T, line string) string {
	t.Helper()
	_, rest, ok := strings.Cut(strings.TrimSpace(line), `"level"`)
	require.True(t, ok, line)
	return `{"level"` + rest
}

// domains を書かない、または何も書けない構成では、前と同じハンドラーにする
// (記録ごとの名前の解決をしない)。
func TestHandler_PlainWithoutDomains(t *testing.T) {
	for _, opts := range []*config.LoggingOptions{nil, {Level: "debug"}, {Domains: map[string]any{}}} {
		_, wrapped := Handler(&bytes.Buffer{}, opts).(*domainHandler)
		assert.False(t, wrapped, "%+v", opts)
	}
	assert.Equal(t, slog.DiscardHandler, Handler(&bytes.Buffer{}, &config.LoggingOptions{Level: "off"}))
	assert.Equal(t, slog.DiscardHandler, Handler(&bytes.Buffer{}, &config.LoggingOptions{Level: "off", Domains: map[string]any{"queue": "off"}}))
	h := Handler(&bytes.Buffer{}, &config.LoggingOptions{Level: "error", Domains: map[string]any{"queue": "warn", "db": "info"}})
	assert.True(t, h.Enabled(context.Background(), slog.LevelInfo), "the lowest domain level must pass Enabled")
	assert.False(t, h.Enabled(context.Background(), slog.LevelDebug))
}

// 同じ PC の 2 回目からは表を引く。表の閾値が使われることを確かめる。
func TestDomainHandler_CachesThresholdPerPC(t *testing.T) {
	var buf bytes.Buffer
	h := Handler(&buf, &config.LoggingOptions{Level: "warn", Domains: map[string]any{"queue": "debug"}}).(*domainHandler)
	ctx := context.Background()
	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	require.NoError(t, h.Handle(ctx, slog.NewRecord(time.Now(), slog.LevelDebug, "first", pcs[0])))
	assert.Empty(t, buf.String(), "logsetup is not under queue")
	h.byPC.Store(pcs[0], threshold{level: slog.LevelDebug})
	require.NoError(t, h.Handle(ctx, slog.NewRecord(time.Now(), slog.LevelDebug, "second", pcs[0])))
	assert.Contains(t, buf.String(), "second")
	// WithAttrs の写しも同じ表を使う。
	c := h.WithAttrs([]slog.Attr{slog.Int("a", 1)}).(*domainHandler)
	assert.Same(t, h.byPC, c.byPC)
}
