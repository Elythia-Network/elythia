package config

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// Log formats accepted in `logging.format` (upstream LogFormat).
const (
	LogFormatPretty = "pretty"
	LogFormatJSON   = "json"
)

// LevelFatal is the slog level used for upstream's `fatal` threshold.
//
// slog に fatal は無い。本家の順序 (debug < info < warn < error < fatal) を保つため、
// error の 1 段上に置く。
const LevelFatal = slog.LevelError + 4

var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
	"fatal": LevelFatal,
}

var accessStatusClasses = []string{"2xx", "3xx", "4xx", "5xx"}

// AccessLogOptions mirrors upstream `logging.access`.
type AccessLogOptions struct {
	StatusClasses []string `mapstructure:"statusClasses"`
	// Bodies is read only to warn that Elythia does not record bodies.
	Bodies *AccessLogBodyOptions `mapstructure:"bodies"`
}

// AccessLogBodyOptions mirrors upstream `logging.access.bodies`.
type AccessLogBodyOptions struct {
	Request  bool `mapstructure:"request"`
	Response bool `mapstructure:"response"`
	MaxBytes *int `mapstructure:"maxBytes"`
}

// maxAccessBodyBytes is upstream's upper bound of `logging.access.bodies.maxBytes`.
const maxAccessBodyBytes = 128 * 1024

// validateLogging rejects values upstream would refuse to start with.
//
// 本家も不正な値なら起動を止める (LogManager の validateLogLevel など)。黙って既定に
// 戻すと、書いた設定が効いていないことに気付けない。
func validateLogging(o *LoggingOptions) error {
	if o == nil {
		return nil
	}
	if !validLogLevel(o.Level) {
		return fmt.Errorf("logging.level must be one of debug, info, warn, error, fatal, or off (got %q)", o.Level)
	}
	if err := validateLogDomains(o.Domains); err != nil {
		return err
	}
	if o.Format != "" && o.Format != LogFormatPretty && o.Format != LogFormatJSON {
		return fmt.Errorf("logging.format must be pretty or json (got %q)", o.Format)
	}
	if o.Access != nil {
		for i, c := range o.Access.StatusClasses {
			if !slices.Contains(accessStatusClasses, c) {
				return fmt.Errorf("logging.access.statusClasses[%d] must be one of 2xx, 3xx, 4xx, or 5xx (got %q)", i, c)
			}
		}
		if b := o.Access.Bodies; b != nil && b.MaxBytes != nil && (*b.MaxBytes <= 0 || *b.MaxBytes > maxAccessBodyBytes) {
			return fmt.Errorf("logging.access.bodies.maxBytes must be a positive integer no greater than %d", maxAccessBodyBytes)
		}
	}
	return nil
}

func validLogLevel(level string) bool {
	_, ok := logLevels[level]
	return ok || level == "" || level == "off"
}

// validateLogDomains checks every name and level under `logging.domains`.
//
// 名前の規則は本家 (LogManager の validateDomainName) と同じ。null の値も、本家と
// 同じく止める。
func validateLogDomains(domains map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(domains)) {
		if name == "" || trimJSSpace(name) != name || slices.Contains(strings.Split(name, "."), "") {
			return fmt.Errorf("logging.domains contains an invalid domain name: %q", name)
		}
		k := "logging.domains." + name
		level, ok := domains[name].(string)
		if !ok || level == "" || !validLogLevel(level) {
			return fmt.Errorf("%s must be one of debug, info, warn, error, fatal, or off (got %v)", k, domains[name])
		}
	}
	return nil
}

// trimJSSpace trims what JavaScript's String.prototype.trim does: Unicode
// white space and line terminators, U+FEFF included and U+0085 not.
func trimJSSpace(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return (unicode.IsSpace(r) && r != '\u0085') || r == '\ufeff'
	})
}

// readLogDomains reads `logging.domains` from the config file body as written.
//
// **viper を通さない。** viper はキーの `.` を階層として読むので、本家の例の
// `queue: error` と `queue.deliver: debug` を並べると、`queue` が値と表のどちらにも
// なり、どちらか一方を (実行ごとに違う方を) 黙って落とす。名前は書いたとおり
// (大文字も) に保つ。viper と同じ YAML のライブラリで同じく map へ読む (別名と
// `<<` のマージも同じく解ける)。`logging` と `domains` のキーは、ほかのキーと同じく
// 大文字と小文字を区別せずに探す (viper と読み方をずらさないため)。
func readLogDomains(body []byte) (map[string]any, error) {
	var doc any
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	logging, _ := lookupFold(doc, "logging")
	domains, ok := lookupFold(logging, "domains")
	if !ok || domains == nil {
		return nil, nil
	}
	switch m := domains.(type) {
	case map[string]any:
		return m, nil
	case map[any]any:
		// キーに数などが混ざった表。本家 (JS) では名前はすべて文字列になる。
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[fmt.Sprint(k)] = v
		}
		return out, nil
	}
	return nil, errors.New("logging.domains must be an object")
}

// lookupFold returns the value under key in the map m, matching key
// case-insensitively. The last match in key order wins when several do.
func lookupFold(m any, key string) (any, bool) {
	var (
		v     any
		found bool
		name  string
	)
	visit := func(k string, val any) {
		// 同じ綴りの違うキーが複数あるときに、毎回同じものを選ぶ。
		if strings.EqualFold(k, key) && (!found || k > name) {
			v, found, name = val, true, k
		}
	}
	switch m := m.(type) {
	case map[string]any:
		for k, val := range m {
			visit(k, val)
		}
	case map[any]any:
		for k, val := range m {
			visit(fmt.Sprint(k), val)
		}
	}
	return v, found
}

// DomainLevel is one `logging.domains` entry.
type DomainLevel struct {
	Name  string
	Level slog.Level
	// Off is true for `off`: nothing from the domain is written.
	Off bool
}

// DomainLevels returns the `logging.domains` entries, longest name first (the
// order in which they are matched).
func (o *LoggingOptions) DomainLevels() []DomainLevel {
	if o == nil {
		return nil
	}
	out := make([]DomainLevel, 0, len(o.Domains))
	for name, v := range o.Domains {
		level, _ := v.(string)
		out = append(out, DomainLevel{Name: name, Level: logLevels[level], Off: level == "off"})
	}
	slices.SortFunc(out, func(a, b DomainLevel) int {
		if c := cmp.Compare(len(b.Name), len(a.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// validateLoggingShape rejects `logging.access.statusClasses` written in the
// config file as something other than a list (null included).
//
// mapstructure は文字列 1 つを 1 要素のリストに直して受けてしまう。本家は
// 配列でなければ起動を止める。見るのは設定ファイルの値だけ。環境変数の
// `MK_LOGGING_ACCESS_STATUSCLASSES=4xx,5xx` (カンマ区切りの文字列) は、設定ファイルに
// statusClasses を書いたときだけ効く (bindEnvKeys に入れると、書いていない
// インスタンスでも logging.access ができて、全部書く既定が変わるため)。
func validateLoggingShape(v interface{ Get(string) any }) error {
	// viper の InConfig と Get は null の値を「無い」と答えるので、access の表を
	// 直接見る (`statusClasses: ~` も本家は配列でないとして止める)。キーは
	// viper が小文字にしている。
	access, _ := v.Get("logging.access").(map[string]any)
	raw, ok := access["statusclasses"]
	if !ok {
		return nil
	}
	if _, isList := raw.([]any); !isList {
		return fmt.Errorf("logging.access.statusClasses must be an array (got %v)", raw)
	}
	return nil
}

// LogLevel returns the configured threshold. off is true for `off`, in which
// case nothing should be written.
func (o *LoggingOptions) LogLevel() (level slog.Level, off bool) {
	if o == nil || o.Level == "" {
		return slog.LevelInfo, false
	}
	if o.Level == "off" {
		return 0, true
	}
	return logLevels[o.Level], false
}

// Configured reports whether `logging.level`, `logging.format`, or
// `logging.domains` is set.
//
// 書いていないときは、ロガーを替える前の出力 (GORM の書式、backup の標準の log
// の書式) をそのまま残すために使う。domains だけを書いたときも替える。替えないと
// domains が効かない (GORM の行は slog を通らず、名前で絞れない)。
func (o *LoggingOptions) Configured() bool {
	return o != nil && (o.Level != "" || o.Format != "" || len(o.Domains) > 0)
}

// LogJSON reports whether `logging.format` is json.
func (o *LoggingOptions) LogJSON() bool {
	return o != nil && o.Format == LogFormatJSON
}

// AccessLogged reports whether the access log records a response with status.
//
// **`logging.access` を書かないときは全部書く。** 本家は書かないと何も出さないが、
// Elythia は前からアクセスログを全部書いていたので、合わせると設定を書いていない
// インスタンスで急に消える (docs/divergence/config.md)。書いたときは本家と同じく、
// 挙げた分類だけを書く (空なら何も書かない)。
func (o *LoggingOptions) AccessLogged(status int) bool {
	if o == nil || o.Access == nil {
		return true
	}
	class := fmt.Sprintf("%dxx", status/100)
	return slices.Contains(o.Access.StatusClasses, class)
}

// loggingAccessWritten reports whether the config file has a `logging.access`
// key, even when its value is null or an empty map.
func loggingAccessWritten(v interface{ Get(string) any }) bool {
	logging, _ := v.Get("logging").(map[string]any)
	_, ok := logging["access"]
	return ok
}

// keepWrittenLoggingAccess keeps `logging.access: {}` and `logging.access: ~`
// as "written, nothing listed".
//
// viper は空の表と null の値を Unmarshal で落とすので、そのままだと「書いて
// いない」(全部書く) になる。本家はどちらも何も書かない。
func keepWrittenLoggingAccess(src *Source, written bool) {
	if !written {
		return
	}
	if src.Logging == nil {
		src.Logging = &LoggingOptions{}
	}
	if src.Logging.Access == nil {
		src.Logging.Access = &AccessLogOptions{}
	}
}

// UnsupportedLoggingKeys lists the upstream logging keys that are set but
// have no effect in Elythia, for a startup warning.
func (o *LoggingOptions) UnsupportedLoggingKeys() []string {
	if o == nil {
		return nil
	}
	var keys []string
	// 要求の本文にはパスワードやトークンが入るので、本文は書かない。
	if b := o.Access; b != nil && b.Bodies != nil && (b.Bodies.Request || b.Bodies.Response) {
		keys = append(keys, "logging.access.bodies")
	}
	return keys
}
