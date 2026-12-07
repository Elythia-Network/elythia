// Package logsetup builds the process-wide slog logger from the `logging`
// settings (#3089).
package logsetup

import (
	"io"
	"log/slog"

	"github.com/elythia-network/elythia/internal/config"
)

// Handler returns the slog handler that writes to w as opts asks: text
// (`pretty`, the default) or JSON, at the configured threshold. A nil opts
// gives the defaults (text, info).
//
// `logging.domains` sets the threshold of the loggers it names (LoggerName),
// the longest matching name first, as upstream does.
func Handler(w io.Writer, opts *config.LoggingOptions) slog.Handler {
	return withDomains(opts, func(level slog.Level) slog.Handler {
		ho := &slog.HandlerOptions{Level: level, ReplaceAttr: replaceLevel}
		if opts.LogJSON() {
			return slog.NewJSONHandler(w, ho)
		}
		return slog.NewTextHandler(w, ho)
	})
}

// New returns a logger built with Handler.
func New(w io.Writer, opts *config.LoggingOptions) *slog.Logger {
	return slog.New(Handler(w, opts))
}

// StdlibLevel returns the level at which the standard library's log package
// writes into slog after slog.SetDefault, given opts.
//
// slog.SetDefault は標準の log を INFO の記録として流す。`level: warn` 以上に
// すると、net/http の `http: TLS handshake error` のような、標準の log にしか
// 出ないエラーまで消える。閾値が info より上なら、標準の log もその閾値で書く
// (fatal は error まで。標準の log の行を FATAL と名乗らせない)。
func StdlibLevel(opts *config.LoggingOptions) slog.Level {
	level, _ := opts.LogLevel()
	return min(max(level, slog.LevelInfo), slog.LevelError)
}

// WarnUnsupported logs one warning per upstream logging key that is set but
// has no effect in Elythia.
//
// 書いた設定が黙って効かないと、効いていると思い込んで調べ物を進めてしまう。
func WarnUnsupported(logger *slog.Logger, opts *config.LoggingOptions) {
	for _, key := range opts.UnsupportedLoggingKeys() {
		logger.Warn("this logging setting is not supported and has no effect", "key", key)
	}
}

// replaceLevel names config.LevelFatal "FATAL" instead of slog's "ERROR+4".
func replaceLevel(_ []string, a slog.Attr) slog.Attr {
	if a.Key == slog.LevelKey {
		if l, ok := a.Value.Any().(slog.Level); ok && l == config.LevelFatal {
			a.Value = slog.StringValue("FATAL")
		}
	}
	return a
}
