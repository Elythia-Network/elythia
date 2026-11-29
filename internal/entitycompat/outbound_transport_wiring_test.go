package entitycompat

import (
	"testing"
)

// URL プレビューと media proxy は、自分の constructor で Transport を作った後に
// router から共有の Transport へ差し替える (#3591)。この行を落としても build も
// テストも通り、その経路だけが別の接続のプールに戻る (同じ相手への接続を
// 他の経路と使い回さなくなる) だけで、エラーもログも出ない。`internal/server`
// は router を組み立てるテストが無いので、#2762 と同じ形で呼び出しを固定する。
//
// 差し替えた後の振る舞い (タイムアウトとリダイレクトの扱いを保つこと) は
// `internal/core/urlpreview` / `internal/core/mediaproxy` の transport_test.go が
// 見ている。ここが見るのは router から共有の Transport を渡していることだけ。
//
// 渡すのは outboundRoundTripper (共有の Transport に、プロキシが複数あれば送り直しを
// 重ねたもの、#4291)。outboundTransport を直接渡すと、プロキシへの接続で失敗した
// 要求を次のプロキシで送り直さなくなる。
func TestOutboundTransportIsShared(t *testing.T) {
	assertWired(t, serverPkg,
		"urlPreviewFetcher.SetTransport(s.outboundRoundTripper())",
		"URL プレビューが共有の Transport を使わず、同じ相手への接続を他の経路と使い回さなくなる (#3591)。プロキシの送り直し (#4291) も効かなくなる")
	assertWired(t, serverPkg,
		"proxyService.SetTransport(s.outboundRoundTripper())",
		"media proxy が共有の Transport を使わず、同じ相手への接続を他の経路と使い回さなくなる (#3591)。プロキシの送り直し (#4291) も効かなくなる")
	assertWired(t, serverPkg,
		"s.withProxyFailover(oauthDiscoveryTransport(s.config.AllowedPrivateNetworks, s.config.TestMode, s.outboundOpts()...))",
		"OAuth の client の取得が、プロキシへの接続で失敗した要求を次のプロキシで送り直さなくなる (#4291)")
}
