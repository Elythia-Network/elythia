package config

import (
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/viper"
)

// Warning is a setting that loads without error but has no effect (#3056).
// 起動は止めない。開発の構成や、今動いている構成を起動できなくしないため。
type Warning struct {
	// Key is the environment variable or the configuration key at fault.
	// 値は持たない (秘密の値を含みうるため)。
	Key string
	// Message is the English text for the startup log.
	Message string
	// Detail and Hint are the Japanese text for admin/self-check and doctor.
	Detail string
	Hint   string
}

// Warnings returns what Load found to have no effect. nil for a Config that
// was not built by Load.
func (c *Config) Warnings() []Warning {
	if c == nil {
		return nil
	}
	return c.warnings
}

// nonConfigEnv lists the MK_ variables Elythia reads outside the
// configuration. TestNonConfigEnvMatchesSources がコードの "MK_..." と突き合わせる
// (このファイル自身は読まない。ここに書いた文字列で一覧が満たされないように)。
var nonConfigEnv = []string{
	EnvOnlyQueue,
	EnvOnlyServer,
	"MK_UPSTREAM_DIR",
	"MK_UPSTREAM_REQUIRE",
}

// envName is the variable Viper reads for key (SetEnvPrefix("MK") and the "."
// → "_" replacer in Load).
func envName(key string) string {
	return "MK_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// unusedEnvWarnings reports the MK_ variables in environ that Viper does not
// read.
//
// 効く名前は、Unmarshal が読むキーの一覧 (AllKeys: 設定ファイルのキーと
// bindEnvKeys のキー) から作る。bindEnvKeys の写しを持つと、キーを足したときに
// 片方だけが更新されてずれるため。ファイルに `host:` とだけ書いた (null の)
// キーも AllKeys に入り、MK_ で値を渡せる。
func unusedEnvWarnings(v *viper.Viper, environ []string) []Warning {
	effective := map[string]bool{}
	for _, k := range v.AllKeys() {
		// logging.domains はファイルから直接読む (readLogDomains)。viper の値は使わない。
		if k == "logging.domains" || strings.HasPrefix(k, "logging.domains.") {
			continue
		}
		effective[envName(k)] = true
	}
	var names []string
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		// 空の値は viper も未設定として扱う。消すつもりで空にした変数を責めない。
		if !strings.HasPrefix(name, "MK_") || value == "" || effective[name] || slices.Contains(nonConfigEnv, name) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]Warning, 0, len(names))
	for _, name := range names {
		if name == "MK_LOGGING_DOMAINS" || strings.HasPrefix(name, "MK_LOGGING_DOMAINS_") {
			// ファイルにキーを書いても効かないので、ほかの変数と同じ案内をしない。
			out = append(out, Warning{
				Key:     name,
				Message: "config: environment variable has no effect; logging.domains is read only from the config file",
				Detail:  "環境変数 " + name + " は効いていない (logging.domains は環境変数では変えられない)",
				Hint:    "logging.domains は設定ファイルに書く。docs/configuration.md の「ロギング」を参照",
			})
			continue
		}
		out = append(out, Warning{
			Key:     name,
			Message: "config: environment variable has no effect; the key is neither in the config file nor in bindEnvKeys",
			Detail:  "環境変数 " + name + " は効いていない",
			Hint:    "設定ファイルに対応するキーを書く (コメントアウトされていないか、綴りが合っているかを確かめる)。docs/configuration.md の「環境変数オーバーライド」を参照",
		})
	}
	return out
}

// knownSearchProviders are the fulltextSearch.provider values buildSearchProvider
// (internal/server/search.go) understands, lowercased.
var knownSearchProviders = []string{"", "sqllike", "sqlpgroonga", "meilisearch", "none"}

// settingWarnings reports settings that resolve silently to something else.
func settingWarnings(cfg *Config) []Warning {
	var out []Warning
	if cfg.FulltextSearch != nil {
		provider := strings.ToLower(strings.TrimSpace(cfg.FulltextSearch.Provider))
		switch {
		case !slices.Contains(knownSearchProviders, provider):
			out = append(out, Warning{
				Key:     "fulltextSearch.provider",
				Message: "config: unknown fulltextSearch.provider; falling back to sqlLike",
				Detail:  "fulltextSearch.provider が不明な値なので sqlLike で検索している",
				Hint:    "sqlLike / sqlPgroonga / meilisearch / none のどれかにする",
			})
		case provider == "meilisearch" && (cfg.Meilisearch == nil || cfg.Meilisearch.Host == ""):
			out = append(out, Warning{
				Key:     "meilisearch.host",
				Message: "config: fulltextSearch.provider is meilisearch but meilisearch.host is empty; falling back to sqlLike",
				Detail:  "fulltextSearch.provider が meilisearch なのに meilisearch.host が無いので sqlLike で検索している",
				Hint:    "meilisearch.host を設定する",
			})
		}
	}
	if u, err := url.Parse(cfg.URL); err == nil && u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		out = append(out, Warning{
			Key:     "url",
			Message: "config: url is http; most servers expect https and federation with them breaks",
			Detail:  "url が http なので、https を前提にする相手との連合が壊れる",
			Hint:    "TLS を有効にして url を https へ変える",
		})
	}
	return out
}

// isLoopbackHost reports whether host names this machine. 開発の構成
// (http://localhost:3000) では http が正しいので警告しない。
func isLoopbackHost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
