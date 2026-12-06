package backup

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
)

// #3089: 設定を読んだ後のログは logging の設定で書く。
func TestTake_LogsWithTheConfiguredFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte(`url: https://example.tld/
db: {host: db.example, port: 5432, db: misskey, user: mk, pass: secret}
logging:
  format: json
  domains:
    queue: debug
`), 0o600))
	var stderr bytes.Buffer
	var installed *slog.Logger
	e := env{stdout: &bytes.Buffer{}, stderr: &stderr, setLogger: func(l *slog.Logger) { installed = l }}
	assert.Equal(t, 1, take(t.Context(), e, []string{"-config", path}))
	require.NotNil(t, installed, "the configured logger must become the default")
	installed.Info("via default")
	assert.Contains(t, stderr.String(), `"msg":"via default"`)
	out := stderr.String()
	assert.Contains(t, out, `"key":"logging.domains"`)
	assert.Contains(t, out, `"msg":"elythia backup take: failed to open storage"`)
}

func TestDaemon_LogsWithTheConfiguredFormat(t *testing.T) {
	cfg := cfgWith(nil)
	cfg.Logging = &config.LoggingOptions{Format: "json", Domains: map[string]any{"queue": "debug"}}
	e, stderr, _ := daemonTestEnv(t, cfg)
	var installed *slog.Logger
	e.setLogger = func(l *slog.Logger) { installed = l }
	assert.Equal(t, 1, runDaemon(e, nil))
	assert.Contains(t, stderr.String(), `"key":"logging.domains"`)
	require.NotNil(t, installed, "the configured logger must become the default")
	installed.Info("via default")
	assert.Contains(t, stderr.String(), `"msg":"via default"`)
}

// logging を書いていなければ、既定のロガーは替えない (前と同じ出力のまま)。
func TestDaemon_KeepsTheDefaultLoggerWithoutLoggingSettings(t *testing.T) {
	for _, l := range []*config.LoggingOptions{nil, {Domains: map[string]any{"queue": "debug"}}} {
		cfg := cfgWith(nil)
		cfg.Logging = l
		e, _, _ := daemonTestEnv(t, cfg)
		called := false
		e.setLogger = func(*slog.Logger) { called = true }
		assert.Equal(t, 1, runDaemon(e, nil))
		assert.False(t, called, "%+v", l)
	}
}

func TestTake_KeepsTheDefaultLoggerWithoutLoggingSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte(`url: https://example.tld/
db: {host: db.example, port: 5432, db: misskey, user: mk, pass: secret}
`), 0o600))
	called := false
	var stderr bytes.Buffer
	e := env{stdout: &bytes.Buffer{}, stderr: &stderr, setLogger: func(*slog.Logger) { called = true }}
	assert.Equal(t, 1, take(t.Context(), e, []string{"-config", path}))
	assert.Contains(t, stderr.String(), "failed to open storage", "the config must have been read")
	assert.False(t, called)
}
