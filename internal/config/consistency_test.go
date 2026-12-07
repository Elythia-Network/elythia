package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func warningKeys(cfg *Config) []string {
	var keys []string
	for _, w := range cfg.Warnings() {
		keys = append(keys, w.Key)
	}
	return keys
}

// 効かない MK_ は警告し、効くものは警告しない。判定は viper が実際に読むかと
// 一致させる (警告した変数は値に効いておらず、警告しない変数は効いている)。
func TestLoad_UnusedEnvWarnings(t *testing.T) {
	// ファイルに無く bindEnvKeys にも無い。
	t.Setenv("MK_MEILISEARCH_APIKEY", "k")
	// 綴りの間違い。
	t.Setenv("MK_DB_HOTS", "db.example")
	// bindEnvKeys にある。
	t.Setenv("MK_DB_HOST", "db.example")
	// bindEnvKeys に無いが、ファイルにキーがある。
	t.Setenv("MK_FULLTEXTSEARCH_PROVIDER", "sqlPgroonga")
	// 設定ではない変数。
	t.Setenv("MK_ONLY_QUEUE", "1")
	// 空の値は viper も未設定として扱う。
	t.Setenv("MK_NOT_A_KEY", "")
	// ファイルで null のキー (`host:` だけの行) も、キーはあるので効く。
	t.Setenv("MK_MEILISEARCH_HOST", "meili.example")
	// 一覧のキーは、ファイルにあれば効く。
	t.Setenv("MK_PROXYBYPASSHOSTS", "a.example,b.example")

	cfg, err := Load(writeTestConfig(t, testYAML+"fulltextSearch:\n  provider: sqlLike\nmeilisearch:\n  host:\n  port: '7700'\nproxyBypassHosts: [c.example]\n"))
	require.NoError(t, err)
	keys := warningKeys(cfg)

	assert.Contains(t, keys, "MK_MEILISEARCH_APIKEY")
	assert.Contains(t, keys, "MK_DB_HOTS")
	require.NotNil(t, cfg.Meilisearch)
	assert.Empty(t, cfg.Meilisearch.APIKey, "a warned variable must really have no effect")
	assert.Equal(t, "meili.example", cfg.Meilisearch.Host)

	for _, k := range []string{"MK_DB_HOST", "MK_FULLTEXTSEARCH_PROVIDER", "MK_ONLY_QUEUE", "MK_NOT_A_KEY", "MK_MEILISEARCH_HOST", "MK_PROXYBYPASSHOSTS"} {
		assert.NotContains(t, keys, k)
	}
	assert.Equal(t, "db.example", cfg.DB.Host)
	assert.Equal(t, "sqlPgroonga", cfg.FulltextSearch.Provider)
	assert.Equal(t, []string{"a.example", "b.example"}, cfg.ProxyBypassHosts)

	for _, w := range cfg.Warnings() {
		if w.Key == "MK_DB_HOTS" {
			assert.NotContains(t, w.Message+w.Detail+w.Hint, "db.example", "values may be secrets")
			assert.NotEmpty(t, w.Message)
			assert.NotEmpty(t, w.Hint)
		}
	}
	// 名前の順に並ぶ (起動のたびに順序が変わらない)。
	var envKeys []string
	for _, k := range keys {
		if strings.HasPrefix(k, "MK_") {
			envKeys = append(envKeys, k)
		}
	}
	assert.True(t, slices.IsSorted(envKeys), "%v", envKeys)
}

func TestUnusedEnvWarnings_Environ(t *testing.T) {
	v := viper.New()
	bindEnvKeys(v)
	got := unusedEnvWarnings(v, []string{
		"MK_URL=https://a.example",
		"MK_ZZZ=1",
		"MK_AAA=1",
		"mk_lower=1",
		"PATH=/bin",
		"MK_ONLY_SERVER=1",
		"MK_EMPTY=",
		"MK_BROKEN",
	})
	var keys []string
	for _, w := range got {
		keys = append(keys, w.Key)
	}
	assert.Equal(t, []string{"MK_AAA", "MK_ZZZ"}, keys)
}

func TestSettingWarnings(t *testing.T) {
	https := "https://a.example"
	cases := []struct {
		name string
		cfg  *Config
		want []string
	}{
		{"defaults", &Config{URL: https}, nil},
		{"sqlLike any case", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: " SQLLike "}}, nil},
		{"pgroonga", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: "sqlPgroonga"}}, nil},
		{"none", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: "none"}}, nil},
		{"empty provider", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{}}, nil},
		{"unknown provider", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: "elasticsearch"}}, []string{"fulltextSearch.provider"}},
		{"meilisearch without block", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: "meilisearch"}}, []string{"meilisearch.host"}},
		{"meilisearch without host", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: "meilisearch"}, Meilisearch: &MeilisearchOptions{Port: "7700"}}, []string{"meilisearch.host"}},
		{"meilisearch with host", &Config{URL: https, FulltextSearch: &FulltextSearchOptions{Provider: "Meilisearch"}, Meilisearch: &MeilisearchOptions{Host: "meili"}}, nil},
		{"meilisearch block unused", &Config{URL: https, Meilisearch: &MeilisearchOptions{}}, nil},
		{"http remote", &Config{URL: "http://a.example"}, []string{"url"}},
		{"http localhost", &Config{URL: "http://localhost:3000"}, nil},
		{"http sub.localhost", &Config{URL: "http://mk.localhost"}, nil},
		{"http localhost any case", &Config{URL: "http://LocalHost:3000"}, nil},
		{"http loopback v4", &Config{URL: "http://127.0.0.2:3000"}, nil},
		{"http loopback v6", &Config{URL: "http://[::1]:3000"}, nil},
		{"http private", &Config{URL: "http://192.168.1.2"}, []string{"url"}},
		{"both", &Config{URL: "http://a.example", FulltextSearch: &FulltextSearchOptions{Provider: "x"}}, []string{"fulltextSearch.provider", "url"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var keys []string
			for _, w := range settingWarnings(tt.cfg) {
				keys = append(keys, w.Key)
				assert.NotEmpty(t, w.Message)
				assert.NotEmpty(t, w.Detail)
				assert.NotEmpty(t, w.Hint)
			}
			assert.Equal(t, tt.want, keys)
		})
	}
}

// 起動を止めず、Load の結果に載る。
func TestLoad_SettingWarnings(t *testing.T) {
	yaml := strings.Replace(testYAML, "url: https://misskey.example.com", "url: http://misskey.example.com", 1)
	cfg, err := Load(writeTestConfig(t, yaml+"fulltextSearch:\n  provider: meilisearch\n"))
	require.NoError(t, err)
	keys := warningKeys(cfg)
	assert.Contains(t, keys, "url")
	assert.Contains(t, keys, "meilisearch.host")

	cfg, err = Load(writeTestConfig(t, testYAML))
	require.NoError(t, err)
	assert.NotContains(t, warningKeys(cfg), "url")
}

func TestWarnings_NilConfig(t *testing.T) {
	assert.Nil(t, (*Config)(nil).Warnings())
	assert.Nil(t, (&Config{}).Warnings())
}

// nonConfigEnv は、Go のコード (テストを除く) が "MK_..." の文字列で読む変数の
// うち、設定のキーではないもの全部と一致する。足し忘れると、その変数を渡した
// 構成で起動のたびに誤った警告が出る。
func TestNonConfigEnvMatchesSources(t *testing.T) {
	out, err := exec.Command("git", "-C", "../..", "ls-files", "-z", "--", "*.go").Output()
	require.NoError(t, err, "git ls-files")
	re := regexp.MustCompile(`"(MK_[A-Z0-9_]+)"`)
	found := map[string]bool{}
	for _, f := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		// 一覧を書いたファイル自身は読まない。読むと、文字列で書いた項目が
		// それだけで「読まれている」側に入り、使われなくなっても気付けない。
		if strings.HasSuffix(f, "_test.go") || f == "internal/config/consistency.go" {
			continue
		}
		body, err := os.ReadFile(filepath.Join("../..", f))
		require.NoError(t, err, f)
		for _, m := range re.FindAllStringSubmatch(string(body), -1) {
			found[m[1]] = true
		}
	}
	require.Contains(t, found, EnvOnlyQueue, "the scan must find the variables role.go reads")

	v := viper.New()
	bindEnvKeys(v)
	bound := map[string]bool{}
	for _, k := range v.AllKeys() {
		bound[envName(k)] = true
	}
	for name := range found {
		if !bound[name] {
			assert.Contains(t, nonConfigEnv, name, "%s is read outside the config; add it to nonConfigEnv", name)
		}
	}
	for _, name := range nonConfigEnv {
		assert.True(t, found[name], "%s is in nonConfigEnv but no code reads it", name)
		assert.False(t, bound[name], "%s is a config key; drop it from nonConfigEnv", name)
	}
}

// example のように `meilisearch:` の親だけを書いた (null の) 構成では、子のキーが
// 無いので MK_MEILISEARCH_HOST は効かない。一番よく踏む形。
func TestLoad_UnusedEnvWarnings_NullParent(t *testing.T) {
	t.Setenv("MK_MEILISEARCH_HOST", "meili.example")
	cfg, err := Load(writeTestConfig(t, testYAML+"meilisearch:\n"))
	require.NoError(t, err)
	assert.Contains(t, warningKeys(cfg), "MK_MEILISEARCH_HOST")
	if cfg.Meilisearch != nil {
		assert.Empty(t, cfg.Meilisearch.Host)
	}
}
