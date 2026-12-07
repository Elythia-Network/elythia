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
		{Domains: map[string]any{"queue": "error", "queue.deliver": "debug", "db.sql": "off", "Core.Boot": "fatal"}},
		// 本家の trim() は U+0085 を落とさないので、名前の一部として通す。
		{Domains: map[string]any{"queue\u0085": "debug"}},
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
		{&LoggingOptions{Domains: map[string]any{"db.sql": 3}}, "logging.domains.db.sql"},
		{&LoggingOptions{Domains: map[string]any{"db.sql": nil}}, "logging.domains.db.sql"},
		{&LoggingOptions{Domains: map[string]any{"db": map[string]any{"sql": "off"}}}, "logging.domains.db"},
		{&LoggingOptions{Domains: map[string]any{"": "debug"}}, "invalid domain name"},
		{&LoggingOptions{Domains: map[string]any{" queue": "debug"}}, "invalid domain name"},
		// 本家の trim() は U+FEFF も空白として落とす。
		{&LoggingOptions{Domains: map[string]any{"\ufeffqueue": "debug"}}, "invalid domain name"},
		{&LoggingOptions{Domains: map[string]any{"queue\u3000": "debug"}}, "invalid domain name"},
		{&LoggingOptions{Domains: map[string]any{"queue..deliver": "debug"}}, "invalid domain name"},
		{&LoggingOptions{Domains: map[string]any{".queue": "debug"}}, "invalid domain name"},
		{&LoggingOptions{Domains: map[string]any{"queue.": "debug"}}, "invalid domain name"},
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
	assert.Equal(t, []string{"logging.access.bodies"}, (&LoggingOptions{
		Domains: map[string]any{"queue": "error"},
		Access:  &AccessLogOptions{Bodies: &AccessLogBodyOptions{Response: true}},
	}).UnsupportedLoggingKeys(), "domains work since #4371")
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
	assert.Equal(t, []string{"logging.access.bodies"}, cfg.Logging.UnsupportedLoggingKeys())
	assert.Equal(t, map[string]any{"queue.deliver": "debug"}, cfg.Logging.Domains)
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
		// 本家は null の値も、表でない domains も止める。
		"logging:\n  domains:\n    queue.deliver:\n",
		"logging:\n  domains: [queue]\n",
		"logging:\n  domains: queue\n",
		"logging:\n  domains:\n    queue..deliver: debug\n",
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
	assert.False(t, (&LoggingOptions{Domains: map[string]any{}}).Configured())
	assert.True(t, (&LoggingOptions{Domains: map[string]any{"queue": "debug"}}).Configured())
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

// 本家の例の形 (`queue` と `queue.deliver` を並べる) を、書いたとおりの名前で
// 読む。viper を通すと、どちらか一方が (実行ごとに違う方が) 落ちる (#4371)。
func TestLoad_LoggingDomains(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, testYAML+`logging:
  domains:
    core.boot: info
    queue: error
    queue.deliver: debug
    db.sql: off
    Activitypub: warn
`))
	require.NoError(t, err)
	require.NotNil(t, cfg.Logging)
	assert.Equal(t, map[string]any{
		"core.boot": "info", "queue": "error", "queue.deliver": "debug", "db.sql": "off", "Activitypub": "warn",
	}, cfg.Logging.Domains)
	assert.True(t, cfg.Logging.Configured(), "domains alone must rebuild the logger")
	assert.Empty(t, cfg.Logging.UnsupportedLoggingKeys())

	// logging と domains のキーは、viper のほかのキーと同じく大文字と小文字を区別しない。
	// ロガーの名前は書いたとおり。
	cfg, err = Load(writeTestConfig(t, testYAML+"Logging:\n  Domains:\n    Queue: warn\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"Queue": "warn"}, cfg.Logging.Domains)

	// YAML の別名も、ほかのキーと同じく解いて読む。
	cfg, err = Load(writeTestConfig(t, testYAML+"x-levels: &levels\n  queue: warn\nlogging:\n  domains: *levels\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"queue": "warn"}, cfg.Logging.Domains)
	cfg, err = Load(writeTestConfig(t, testYAML+"x-logging: &logging\n  domains:\n    db: error\nlogging: *logging\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"db": "error"}, cfg.Logging.Domains)
	// `<<` のマージも、viper と同じく解く。
	cfg, err = Load(writeTestConfig(t, testYAML+"x-base: &base\n  domains:\n    db: error\nlogging:\n  <<: *base\n  level: info\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"db": "error"}, cfg.Logging.Domains)
	assert.Equal(t, "info", cfg.Logging.Level)
	// 数のキーは、本家 (JS) と同じく文字列の名前として読む。
	cfg, err = Load(writeTestConfig(t, testYAML+"logging:\n  domains:\n    1: debug\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"1": "debug"}, cfg.Logging.Domains)

	for _, body := range []string{"", "logging:\n  level: info\n", "logging:\n  domains:\n", "logging:\n  domains: {}\n", "logging:\n  domains: ~\n"} {
		cfg, err := Load(writeTestConfig(t, testYAML+body))
		require.NoError(t, err, body)
		assert.Empty(t, cfg.Logging.DomainLevels(), body)
		assert.False(t, cfg.Logging.Configured() && cfg.Logging.Level == "", "an empty domains must not rebuild the logger: %q", body)
	}
}

// domains は環境変数では変えられない。渡しても効かないことを #3056 の警告で知らせる。
func TestLoad_LoggingDomainsIgnoreEnv(t *testing.T) {
	t.Setenv("MK_LOGGING_DOMAINS_QUEUE_DELIVER", "error")
	cfg, err := Load(writeTestConfig(t, testYAML+"logging:\n  domains:\n    queue.deliver: debug\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"queue.deliver": "debug"}, cfg.Logging.Domains)
	assert.Contains(t, warningKeys(cfg), "MK_LOGGING_DOMAINS_QUEUE_DELIVER")
	for _, w := range cfg.Warnings() {
		if w.Key == "MK_LOGGING_DOMAINS_QUEUE_DELIVER" {
			assert.Contains(t, w.Message, "read only from the config file")
			assert.Contains(t, w.Hint, "設定ファイルに書く")
		}
	}

	// domains を null や空の表で書いたときの、domains そのものの変数も効かない。
	for _, body := range []string{"logging:\n  domains:\n", "logging:\n  domains: {}\n"} {
		t.Setenv("MK_LOGGING_DOMAINS", "queue")
		cfg, err := Load(writeTestConfig(t, testYAML+body))
		require.NoError(t, err)
		assert.Empty(t, cfg.Logging.DomainLevels(), body)
		assert.Contains(t, warningKeys(cfg), "MK_LOGGING_DOMAINS", body)
	}
}

func TestLoggingOptions_DomainLevels(t *testing.T) {
	assert.Nil(t, (*LoggingOptions)(nil).DomainLevels())
	got := (&LoggingOptions{Domains: map[string]any{
		"queue": "error", "queue.deliver": "debug", "db.sql": "off", "ab": "warn", "aa": "fatal",
	}}).DomainLevels()
	assert.Equal(t, []DomainLevel{
		{Name: "queue.deliver", Level: slog.LevelDebug},
		{Name: "db.sql", Off: true},
		{Name: "queue", Level: slog.LevelError},
		{Name: "aa", Level: LevelFatal},
		{Name: "ab", Level: slog.LevelWarn},
	}, got, "longest first, then by name")
}

// 中身の無い文書 (コメントだけ、空) でも落ちずに「domains 無し」と答える。
func TestReadLogDomains_EmptyDocuments(t *testing.T) {
	for _, body := range []string{"", "# only a comment\n", "---\n", "logging:\n"} {
		got, err := readLogDomains([]byte(body))
		require.NoError(t, err, "%q", body)
		assert.Nil(t, got, "%q", body)
	}
}

// 大文字と小文字だけが違うキーが複数あれば、毎回同じもの (キーの順で最後) を選ぶ。
func TestLookupFold(t *testing.T) {
	for range 20 {
		v, ok := lookupFold(map[string]any{"Domains": 1, "domains": 2, "DOMAINS": 3}, "domains")
		assert.True(t, ok)
		assert.Equal(t, 2, v)
	}
	v, ok := lookupFold(map[any]any{1: "x", "Logging": "y"}, "logging")
	assert.True(t, ok)
	assert.Equal(t, "y", v)
	_, ok = lookupFold("scalar", "logging")
	assert.False(t, ok)
	_, ok = lookupFold(map[string]any{"other": 1}, "logging")
	assert.False(t, ok)
}
