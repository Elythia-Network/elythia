package logsetup

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

func TestNew_DefaultsToTextAtInfo(t *testing.T) {
	for _, opts := range []*config.LoggingOptions{nil, {}, {Format: "pretty"}} {
		var buf bytes.Buffer
		logger := New(&buf, opts)
		logger.Debug("hidden")
		logger.Info("shown", "k", "v")
		assert.Equal(t, 1, strings.Count(buf.String(), "\n"), "%+v: %q", opts, buf.String())
		assert.Contains(t, buf.String(), "level=INFO msg=shown k=v")
	}
}

func TestNew_Level(t *testing.T) {
	cases := []struct {
		level string
		want  []string
	}{
		{"debug", []string{"DEBUG", "INFO", "WARN", "ERROR"}},
		{"warn", []string{"WARN", "ERROR"}},
		{"error", []string{"ERROR"}},
		{"fatal", nil},
		{"off", nil},
	}
	for _, tt := range cases {
		var buf bytes.Buffer
		logger := New(&buf, &config.LoggingOptions{Level: tt.level})
		logger.Debug("m")
		logger.Info("m")
		logger.Warn("m")
		logger.Error("m")
		var got []string
		for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
			if _, rest, ok := strings.Cut(line, "level="); ok {
				got = append(got, strings.Fields(rest)[0])
			}
		}
		assert.Equal(t, tt.want, got, tt.level)
	}
}

func TestNew_FatalIsWrittenAndNamed(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, &config.LoggingOptions{Level: "fatal"})
	logger.Log(t.Context(), config.LevelFatal, "boom")
	assert.Contains(t, buf.String(), "level=FATAL msg=boom")
}

func TestNew_JSON(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, &config.LoggingOptions{Format: "json", Level: "debug"})
	logger.Debug("one", "k", 1)
	logger.Log(t.Context(), config.LevelFatal, "two")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 2)
	var first, second map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &first))
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &second))
	assert.Equal(t, "DEBUG", first["level"])
	assert.Equal(t, "one", first["msg"])
	assert.InDelta(t, 1, first["k"], 0)
	assert.Equal(t, "FATAL", second["level"])
}

func TestWarnUnsupported(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, nil)
	WarnUnsupported(logger, nil)
	WarnUnsupported(logger, &config.LoggingOptions{Level: "info"})
	assert.Empty(t, buf.String())

	WarnUnsupported(logger, &config.LoggingOptions{
		Domains: map[string]any{"queue": "debug"},
		Access:  &config.AccessLogOptions{Bodies: &config.AccessLogBodyOptions{Request: true}},
	})
	out := buf.String()
	assert.Equal(t, 1, strings.Count(out, "level=WARN"), out)
	assert.NotContains(t, out, "key=logging.domains", "domains work since #4371")
	assert.Contains(t, out, "key=logging.access.bodies")
}

func TestStdlibLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"":      slog.LevelInfo,
		"debug": slog.LevelInfo,
		"info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
		"fatal": slog.LevelError,
	}
	for level, want := range cases {
		assert.Equal(t, want, StdlibLevel(&config.LoggingOptions{Level: level}), level)
	}
	assert.Equal(t, slog.LevelInfo, StdlibLevel(nil))
}
