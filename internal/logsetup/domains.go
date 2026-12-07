package logsetup

import (
	"context"
	"log/slog"
	"runtime"
	"strings"
	"sync"

	"github.com/elythia-network/elythia/internal/config"
)

// modulePath is the import path of this module. Logger names of its packages
// drop it (and `internal/`).
const modulePath = "github.com/elythia-network/elythia"

// LoggerName returns the `logging.domains` name of the package that holds the
// function at pc: its import path with `/` turned into `.`, relative to this
// module and without `internal/` (internal/queue/processors →
// queue.processors). "" when pc is unknown.
//
// Elythia のロガーには名前が無く、約1300か所がグローバルのロガーを直接呼ぶ。
// 呼び出しを書き換えず、slog の記録が持つ呼び出し元から名前を決める。
func LoggerName(pc uintptr) string {
	if pc == 0 {
		return ""
	}
	fn, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	return packageName(fn.Function)
}

// packageName maps a fully qualified function name to a logger name.
func packageName(function string) string {
	// 型引数 ("F[...]") の中の "/" や "." に引きずられないよう、先に落とす。
	if i := strings.IndexByte(function, '['); i >= 0 {
		function = function[:i]
	}
	slash := strings.LastIndexByte(function, '/') + 1
	if dot := strings.IndexByte(function[slash:], '.'); dot >= 0 {
		function = function[:slash+dot]
	}
	switch {
	case function == modulePath:
		function = ""
	case strings.HasPrefix(function, modulePath+"/"):
		function = strings.TrimPrefix(strings.TrimPrefix(function, modulePath+"/"), "internal/")
	}
	return strings.ReplaceAll(function, "/", ".")
}

// domainHandler applies `logging.domains` per record. Its Enabled lets through
// everything any domain may write; Handle drops what the record's own
// threshold does not.
//
// slog の Enabled には呼び出し元が渡らないので、名前で絞れるのは Handle だけ。
// domains が全体より低い閾値を持つときは、その閾値の記録まで組み立てることになる。
type domainHandler struct {
	inner   slog.Handler
	min     slog.Level
	global  threshold
	domains []config.DomainLevel
	// byPC は呼び出し元の PC ごとに、一致を調べた結果の閾値を覚える。domains は
	// ハンドラーを作るときに決まり、WithAttrs / WithGroup の写しも同じなので共有する。
	// 名前の解決と domains の走査は PC ごとに 1 回で済む。
	byPC *sync.Map // pc → threshold
}

type threshold struct {
	level slog.Level
	off   bool
}

func (t threshold) allows(l slog.Level) bool { return !t.off && l >= t.level }

func (h *domainHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.min }

func (h *domainHandler) Handle(ctx context.Context, r slog.Record) error {
	if !h.thresholdFor(r.PC).allows(r.Level) {
		return nil
	}
	return h.inner.Handle(ctx, r)
}

func (h *domainHandler) thresholdFor(pc uintptr) threshold {
	if t, ok := h.byPC.Load(pc); ok {
		return t.(threshold)
	}
	t := h.thresholdForName(LoggerName(pc))
	h.byPC.Store(pc, t)
	return t
}

// thresholdForName applies the domain that matches name, as upstream does:
// equal to it or starting with it and a dot, the longest one (domains is
// sorted longest first). The global threshold otherwise.
func (h *domainHandler) thresholdForName(name string) threshold {
	for _, d := range h.domains {
		if name == d.Name || (strings.HasPrefix(name, d.Name) && len(name) > len(d.Name) && name[len(d.Name)] == '.') {
			return threshold{level: d.Level, off: d.Off}
		}
	}
	return h.global
}

func (h *domainHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.inner = h.inner.WithAttrs(attrs)
	return &c
}

func (h *domainHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.inner = h.inner.WithGroup(name)
	return &c
}

// withDomains builds the handler for opts. newInner makes the writing handler
// at the lowest level anything may be written at. Without domains it is the
// plain handler, as before #4371; when nothing can be written it is
// slog.DiscardHandler.
func withDomains(opts *config.LoggingOptions, newInner func(slog.Level) slog.Handler) slog.Handler {
	level, off := opts.LogLevel()
	global := threshold{level: level, off: off}
	domains := opts.DomainLevels()
	if len(domains) == 0 {
		if off {
			return slog.DiscardHandler
		}
		return newInner(level)
	}
	enabled := false
	minLevel := slog.Level(0)
	for _, t := range append([]threshold{global}, domainThresholds(domains)...) {
		if t.off {
			continue
		}
		if !enabled || t.level < minLevel {
			minLevel = t.level
		}
		enabled = true
	}
	if !enabled {
		return slog.DiscardHandler
	}
	return &domainHandler{inner: newInner(minLevel), min: minLevel, global: global, domains: domains, byPC: &sync.Map{}}
}

func domainThresholds(domains []config.DomainLevel) []threshold {
	out := make([]threshold, len(domains))
	for i, d := range domains {
		out[i] = threshold{level: d.Level, off: d.Off}
	}
	return out
}
