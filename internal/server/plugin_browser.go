package server

import (
	"log/slog"

	"github.com/elythia-network/elythia/plugin"
)

// pluginBrowserPolicy is what the enabled plugins ask the browser to allow
// beyond Elythia's defaults (#4477): the union of their
// [plugin.Definition.Browser].
//
// **有効なプラグインの宣言だけを合わせる。** 無効にしたプラグインの分まで緩めると、
// 止めたつもりの機能のために守りが弱いまま残る。
type pluginBrowserPolicy struct {
	allow plugin.BrowserAllowances
}

// newPluginBrowserPolicy also tells the operator, through logger, which
// enabled plugins relax the browser policy and how.
//
// 緩めていることは、管理画面を開かなければ気付けない。起動のたびにログにも出す。
// ログを和を取るのと同じループで出すのは、どちらも「有効なものだけ」の条件で
// 揃えるためと、ログだけを外す変更がテストに見つかるようにするため。
func newPluginBrowserPolicy(logger *slog.Logger, defs []plugin.Definition, settings map[string]map[string]any) pluginBrowserPolicy {
	var p pluginBrowserPolicy
	for _, def := range defs {
		if !pluginEnabled(settings[def.Name]) {
			continue
		}
		b := def.Browser
		if relaxesBrowser(b) {
			logger.Info("plugin relaxes the browser policy", "plugin", def.Name, "allows", browserAllowanceLabels(b))
		}
		p.allow.ConnectAnyHTTPS = p.allow.ConnectAnyHTTPS || b.ConnectAnyHTTPS
		p.allow.WebAssembly = p.allow.WebAssembly || b.WebAssembly
		p.allow.Microphone = p.allow.Microphone || b.Microphone
	}
	return p
}

// cspConnect returns what to add to connect-src.
func (p pluginBrowserPolicy) cspConnect() []string {
	if p.allow.ConnectAnyHTTPS {
		return []string{"https:"}
	}
	return nil
}

// cspScript returns what to add to script-src.
func (p pluginBrowserPolicy) cspScript() []string {
	if p.allow.WebAssembly {
		return []string{"'wasm-unsafe-eval'"}
	}
	return nil
}

// relaxesBrowser reports whether a declaration relaxes anything.
func relaxesBrowser(b plugin.BrowserAllowances) bool {
	return b.ConnectAnyHTTPS || b.WebAssembly || b.Microphone
}

// browserAllowanceLabels describes a declaration for the startup log and the
// control panel, in the terms of the header it changes.
func browserAllowanceLabels(b plugin.BrowserAllowances) []string {
	out := []string{}
	if b.ConnectAnyHTTPS {
		out = append(out, "connect-src https:")
	}
	if b.WebAssembly {
		out = append(out, "script-src 'wasm-unsafe-eval'")
	}
	if b.Microphone {
		out = append(out, "microphone=(self)")
	}
	return out
}
