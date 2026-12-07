package db

import (
	"bytes"
	"context"
	"encoding/json"
	stdlog "log"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/logsetup"
)

// #3089: logging.level か logging.format を書いたときだけ、GORM のログを slog へ流す。
func TestGormLogSink(t *testing.T) {
	for _, l := range []*config.LoggingOptions{nil, {}, {SQL: &config.SQLLoggingOptions{EnableQueryParamLog: true}}} {
		_, isStd := gormLogSink(&config.Config{Logging: l}).(*stdlog.Logger)
		assert.True(t, isStd, "%+v keeps the previous output", l)
	}
	for _, l := range []*config.LoggingOptions{{Level: "warn"}, {Format: "json"}, {Domains: map[string]any{"db": "error"}}} {
		_, isSlog := gormLogSink(&config.Config{Logging: l}).(slogWriter)
		assert.True(t, isSlog, "%+v", l)
	}
}

type gormRecord struct {
	Level  string `json:"level"`
	Msg    string `json:"msg"`
	Logger string `json:"logger"`
}

func slogGormLogger(t *testing.T, cfg *config.Config) (func() []gormRecord, *gorm.Config) {
	t.Helper()
	var buf bytes.Buffer
	lg := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gl := newGormLoggerTo(cfg, slogWriter{logger: func() *slog.Logger { return lg }})
	read := func() []gormRecord {
		var out []gormRecord
		for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var r gormRecord
			require.NoError(t, json.Unmarshal([]byte(line), &r), line)
			out = append(out, r)
		}
		buf.Reset()
		return out
	}
	return read, &gorm.Config{Logger: gl}
}

func TestSlogWriter_LevelsAndOneLinePerRecord(t *testing.T) {
	read, gc := slogGormLogger(t, &config.Config{})
	lg := gc.Logger
	ctx := context.Background()

	lg.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT 1", 0 }, context.DeadlineExceeded)
	lg.Trace(ctx, time.Now().Add(-time.Second), func() (string, int64) { return "SELECT 2", 1 }, nil)
	lg.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT 3", 1 }, nil)
	lg.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT " + secretToken, 0 }, gorm.ErrRecordNotFound)
	lg.Warn(ctx, "warned %d", 1)
	lg.Error(ctx, "failed %d", 2)

	got := read()
	require.Len(t, got, 4, "%+v", got)
	assert.Equal(t, "ERROR", got[0].Level)
	assert.Contains(t, got[0].Msg, "SELECT 1")
	assert.Contains(t, got[0].Msg, context.DeadlineExceeded.Error())
	assert.Equal(t, "WARN", got[1].Level)
	assert.Contains(t, got[1].Msg, "SLOW SQL")
	assert.Contains(t, got[1].Msg, "SELECT 2")
	assert.Equal(t, "WARN", got[2].Level)
	assert.Contains(t, got[2].Msg, "warned 1")
	assert.Equal(t, "ERROR", got[3].Level)
	assert.Contains(t, got[3].Msg, "failed 2")
	for _, r := range got {
		assert.Equal(t, "gorm", r.Logger)
		assert.NotContains(t, r.Msg, "\n")
	}
}

func TestSlogWriter_InfoWhenParamLoggingIsOn(t *testing.T) {
	read, gc := slogGormLogger(t, &config.Config{Logging: &config.LoggingOptions{SQL: &config.SQLLoggingOptions{EnableQueryParamLog: true}}})
	gc.Logger.Trace(context.Background(), time.Now(), func() (string, int64) { return "SELECT 3", 1 }, nil)
	gc.Logger.Info(context.Background(), "noted")
	got := read()
	require.Len(t, got, 2)
	assert.Equal(t, "INFO", got[0].Level)
	assert.Contains(t, got[0].Msg, "SELECT 3")
	assert.Equal(t, "INFO", got[1].Level)
}

// 書くたびに logger を読むので、設定を読んだ後に作り直した既定のロガーへ届く。
func TestSlogWriter_ReadsTheLoggerEachTime(t *testing.T) {
	var a, b bytes.Buffer
	current := slog.New(slog.NewTextHandler(&a, nil))
	w := slogWriter{logger: func() *slog.Logger { return current }}
	w.Printf("%s\n[warn] one", "x.go:1")
	current = slog.New(slog.NewTextHandler(&b, nil))
	w.Printf("%s\n[warn] two", "x.go:2")
	assert.Contains(t, a.String(), "one")
	assert.NotContains(t, a.String(), "two")
	assert.Contains(t, b.String(), "two")
}

// #4371: GORM の行は internal/db から書くので、logging.domains の `db` で絞れる。
func TestSlogWriter_NamedDB(t *testing.T) {
	var buf bytes.Buffer
	lg := slog.New(logsetup.Handler(&buf, &config.LoggingOptions{Domains: map[string]any{"db": "error"}}))
	w := slogWriter{logger: func() *slog.Logger { return lg }}
	w.Printf("%s\n[warn] hidden", "x.go:1")
	w.Printf("%s\n[error] shown", "x.go:2")
	assert.NotContains(t, buf.String(), "hidden")
	assert.Contains(t, buf.String(), "shown")
}
