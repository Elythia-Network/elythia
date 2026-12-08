package entitycompat

import "testing"

// 通報の作成と解決をプラグインへ届ける配線 (#3182)。
//
// **どれを落としても build もテストの組み立ても通る。** observer は nil なら
// 呼ばないだけなので、落ちるのは「プラグインに通報のイベントが届かない」
// ところ。エラーもログも出ない。作成の側を入口 (users の handler や
// federation の processor) に付けると、片方の入口だけ届かなくなる (#3256 で
// Webhook と admin stream に起きたこと) ので、合流する notifier に付ける。
func TestPluginAbuseReportDispatcherIsWired(t *testing.T) {
	const symptom = "通報の作成・解決が、通報のイベントを宣言したプラグインの handler に届かない"
	assertWired(t, serverPkg,
		"newPluginAbuseReportDispatcher(registeredPlugins, s.config.Plugins, s.queueClient, idGen)", symptom)
	assertWired(t, serverPkg, "abuseCreatedNotifier.SetPluginObserver(d)",
		symptom+" (作成。ローカルの通報と Flag の両方)")
	assertWired(t, serverPkg, "adminHandler.SetAbuseReportResolvedObserver(d)", symptom+" (解決)")
}
