package config

import (
	"fmt"
	"log/slog"
	"slices"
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
	// domains は効かないが、本家なら起動を止める値では同じく止める。同じ設定
	// ファイルを TS に戻したときに初めて起動しない、ということを避ける。
	if err := validateLogDomains("logging.domains", o.Domains); err != nil {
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

// validateLogDomains checks every level under `logging.domains`.
//
// viper はキーの `.` を階層として読むので、`queue.deliver: debug` は
// `{queue: {deliver: debug}}` の形で来る。入れ子をたどって葉を確かめる。
func validateLogDomains(key string, domains map[string]any) error {
	for name, v := range domains {
		k := key + "." + name
		switch v := v.(type) {
		case map[string]any:
			if err := validateLogDomains(k, v); err != nil {
				return err
			}
		case string:
			if v == "" || !validLogLevel(v) {
				return fmt.Errorf("%s must be one of debug, info, warn, error, fatal, or off (got %q)", k, v)
			}
		default:
			return fmt.Errorf("%s must be one of debug, info, warn, error, fatal, or off (got %v)", k, v)
		}
	}
	return nil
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

// Configured reports whether `logging.level` or `logging.format` is set.
//
// 書いていないときは、ロガーを替える前の出力 (GORM の書式、backup の標準の log
// の書式) をそのまま残すために使う。
func (o *LoggingOptions) Configured() bool {
	return o != nil && (o.Level != "" || o.Format != "")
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
	if len(o.Domains) > 0 {
		keys = append(keys, "logging.domains")
	}
	// 要求の本文にはパスワードやトークンが入るので、本文は書かない。
	if b := o.Access; b != nil && b.Bodies != nil && (b.Bodies.Request || b.Bodies.Response) {
		keys = append(keys, "logging.access.bodies")
	}
	return keys
}
