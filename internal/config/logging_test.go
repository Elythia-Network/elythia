package config

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateLogging(t *testing.T) {
	valid := []*LoggingOptions{
		nil,
		{},
		{Level: "debug", Format: "pretty"},
		{Level: "fatal", Format: "json"},
		{Level: "off"},
		{Access: &AccessLogOptions{StatusClasses: []string{"2xx", "3xx", "4xx", "5xx"}}},
		{Access: &AccessLogOptions{StatusClasses: []string{}}},
		{Domains: map[string]any{"queue": "error", "db": map[string]any{"sql": "off"}}},
		{Access: &AccessLogOptions{Bodies: &AccessLogBodyOptions{MaxBytes: new(1)}}},
		{Access: &AccessLogOptions{Bodies: &AccessLogBodyOptions{MaxBytes: new(128 * 1024)}}},
	}
	for _, o := range valid {
		assert.NoError(t, validateLogging(o), "%+v", o)
	}

	invalid := []struct {
		opts *LoggingOptions
		want string
	}{
		{&LoggingOptions{Level: "trace"}, "logging.level"},
		{&LoggingOptions{Level: "INFO"}, "logging.level"},
		{&LoggingOptions{Format: "text"}, "logging.format"},
		{&LoggingOptions{Access: &AccessLogOptions{StatusClasses: []string{"2xx", "1xx"}}}, "logging.access.statusClasses[1]"},
		{&LoggingOptions{Domains: map[string]any{"queue": "verbose"}}, "logging.domains.queue"},
		{&LoggingOptions{Domains: map[string]any{"queue": ""}}, "logging.domains.queue"},
		{&LoggingOptions{Domains: map[string]any{"db": map[string]any{"sql": 3}}}, "logging.domains.db.sql"},
		{&LoggingOptions{Access: &AccessLogOptions{Bodies: &AccessLogBodyOptions{MaxBytes: new(0)}}}, "logging.access.bodies.maxBytes"},
		{&LoggingOptions{Access: &AccessLogOptions{Bodies: &AccessLogBodyOptions{MaxBytes: new(128*1024 + 1)}}}, "logging.access.bodies.maxBytes"},
	}
	for _, tt := range invalid {
		err := validateLogging(tt.opts)
		require.Error(t, err, "%+v", tt.opts)
		assert.Contains(t, err.Error(), tt.want)
	}
}

func TestLoggingOptions_LogLevel(t *testing.T) {
	cases := []struct {
		opts    *LoggingOptions
		want    slog.Level
		wantOff bool
	}{
		{nil, slog.LevelInfo, false},
		{&LoggingOptions{}, slog.LevelInfo, false},
		{&LoggingOptions{Level: "debug"}, slog.LevelDebug, false},
		{&LoggingOptions{Level: "info"}, slog.LevelInfo, false},
		{&LoggingOptions{Level: "warn"}, slog.LevelWarn, false},
		{&LoggingOptions{Level: "error"}, slog.LevelError, false},
		{&LoggingOptions{Level: "fatal"}, LevelFatal, false},
		{&LoggingOptions{Level: "off"}, 0, true},
	}
	for _, tt := range cases {
		level, off := tt.opts.LogLevel()
		assert.Equal(t, tt.wantOff, off, "%+v", tt.opts)
		if !tt.wantOff {
			assert.Equal(t, tt.want, level, "%+v", tt.opts)
		}
	}
	assert.Greater(t, LevelFatal, slog.LevelError)
}

func TestLoggingOptions_LogJSON(t *testing.T) {
	assert.False(t, (*LoggingOptions)(nil).LogJSON())
	assert.False(t, (&LoggingOptions{}).LogJSON())
	assert.False(t, (&LoggingOptions{Format: "pretty"}).LogJSON())
	assert.True(t, (&LoggingOptions{Format: "json"}).LogJSON())
}

func TestLoggingOptions_AccessLogged(t *testing.T) {
	statuses := []int{101, 200, 302, 404, 503}
	// 書かないときは、前からの挙動どおり全部書く。
	for _, o := range []*LoggingOptions{nil, {}, {Level: "warn"}} {
		for _, s := range statuses {
			assert.True(t, o.AccessLogged(s), "%+v %d", o, s)
		}
	}
	none := &LoggingOptions{Access: &AccessLogOptions{}}
	for _, s := range statuses {
		assert.False(t, none.AccessLogged(s), "empty statusClasses logs nothing (%d)", s)
	}
	errorsOnly := &LoggingOptions{Access: &AccessLogOptions{StatusClasses: []string{"4xx", "5xx"}}}
	got := map[int]bool{}
	for _, s := range statuses {
		got[s] = errorsOnly.AccessLogged(s)
	}
	assert.Equal(t, map[int]bool{101: false, 200: false, 302: false, 404: true, 503: true}, got)
}

func TestLoggingOptions_UnsupportedLoggingKeys(t *testing.T) {
	assert.Empty(t, (*LoggingOptions)(nil).UnsupportedLoggingKeys())
	assert.Empty(t, (&LoggingOptions{Level: "debug", Access: &AccessLogOptions{
		StatusClasses: []string{"5xx"},
		Bodies:        &AccessLogBodyOptions{MaxBytes: new(1024)},
	}}).UnsupportedLoggingKeys(), "bodies without request/response records nothing upstream either")
	assert.Equal(t, []string{"logging.domains", "logging.access.bodies"}, (&LoggingOptions{
		Domains: map[string]any{"queue": "error"},
		Access:  &AccessLogOptions{Bodies: &AccessLogBodyOptions{Response: true}},
	}).UnsupportedLoggingKeys())
	assert.Equal(t, []string{"logging.access.bodies"}, (&LoggingOptions{
		Access: &AccessLogOptions{Bodies: &AccessLogBodyOptions{Request: true}},
	}).UnsupportedLoggingKeys())
}

func TestLoad_Logging(t *testing.T) {
	path := writeTestConfig(t, testYAML+`logging:
  level: warn
  format: json
  domains:
    queue.deliver: debug
  access:
    statusClasses: ['4xx', '5xx']
    bodies:
      request: true
  sql:
    enableQueryParamLogging: true
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Logging)
	assert.Equal(t, "warn", cfg.Logging.Level)
	assert.Equal(t, "json", cfg.Logging.Format)
	require.NotNil(t, cfg.Logging.Access)
	assert.Equal(t, []string{"4xx", "5xx"}, cfg.Logging.Access.StatusClasses)
	assert.Equal(t, []string{"logging.domains", "logging.access.bodies"}, cfg.Logging.UnsupportedLoggingKeys())
	require.NotNil(t, cfg.Logging.SQL)
	assert.True(t, cfg.Logging.SQL.EnableQueryParamLog)
}

func TestLoad_LoggingEnvOverride(t *testing.T) {
	t.Setenv("MK_LOGGING_LEVEL", "debug")
	t.Setenv("MK_LOGGING_FORMAT", "json")
	// 設定ファイルに logging を書かなくても、環境変数だけで効く。
	cfg, err := Load(writeTestConfig(t, testYAML))
	require.NoError(t, err)
	require.NotNil(t, cfg.Logging)
	assert.Equal(t, "debug", cfg.Logging.Level)
	assert.True(t, cfg.Logging.LogJSON())
	assert.True(t, cfg.Logging.AccessLogged(200), "the env alone must not turn the access log off")
}

func TestLoad_LoggingRejectsInvalidValues(t *testing.T) {
	for _, body := range []string{
		"logging:\n  level: verbose\n",
		"logging:\n  format: text\n",
		"logging:\n  access:\n    statusClasses: ['2XX']\n",
		// 本家は配列でなければ止める。mapstructure は文字列を 1 要素に直して受けてしまう。
		"logging:\n  access:\n    statusClasses: '4xx'\n",
		"logging:\n  access:\n    statusClasses: ~\n",
		"logging:\n  domains:\n    queue.deliver: loud\n",
	} {
		_, err := Load(writeTestConfig(t, testYAML+body))
		assert.ErrorContains(t, err, "logging.", body)
	}
	t.Setenv("MK_LOGGING_LEVEL", "loud")
	_, err := Load(writeTestConfig(t, testYAML))
	assert.ErrorContains(t, err, "logging.level")
}

// 一覧の形を確かめるのは設定ファイルの値だけ。環境変数はほかの一覧と同じく
// カンマ区切りの文字列で渡す。
func TestLoad_LoggingStatusClassesFromEnv(t *testing.T) {
	t.Setenv("MK_LOGGING_ACCESS_STATUSCLASSES", "4xx,5xx")
	cfg, err := Load(writeTestConfig(t, testYAML+"logging:\n  access:\n    statusClasses: ['2xx']\n"))
	require.NoError(t, err)
	require.NotNil(t, cfg.Logging.Access)
	assert.Equal(t, []string{"4xx", "5xx"}, cfg.Logging.Access.StatusClasses)
}

func TestLoggingOptions_Configured(t *testing.T) {
	assert.False(t, (*LoggingOptions)(nil).Configured())
	assert.False(t, (&LoggingOptions{SQL: &SQLLoggingOptions{}, Access: &AccessLogOptions{}}).Configured())
	assert.True(t, (&LoggingOptions{Level: "info"}).Configured())
	assert.True(t, (&LoggingOptions{Format: "pretty"}).Configured())
}

// 本家は logging.access を空の表か null で書くと何も書かない。書いていないとき
// (全部書く) と区別する。
func TestLoad_LoggingAccessWrittenEmpty(t *testing.T) {
	for _, body := range []string{"logging:\n  access: {}\n", "logging:\n  access: ~\n", "logging:\n  level: info\n  access:\n"} {
		cfg, err := Load(writeTestConfig(t, testYAML+body))
		require.NoError(t, err, body)
		assert.False(t, cfg.Logging.AccessLogged(200), body)
	}
	for _, body := range []string{"", "logging:\n  level: info\n"} {
		cfg, err := Load(writeTestConfig(t, testYAML+body))
		require.NoError(t, err, body)
		assert.True(t, cfg.Logging.AccessLogged(200), body)
	}
}
