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
// 渡すのは outboundRoundTripperFor (共有の Transport に、プロキシが複数あれば送り直しを
// 重ね (#4291)、その上に用途ごとに数える層と印を重ねたもの、#4303)。outboundTransport を
// 直接渡すと、プロキシへの接続で失敗した要求を次のプロキシで送り直さず、要求も数えない。
// 用途を取り違えても build もテストも通り、件数が別の用途に紛れるだけなので、ここで
// 渡す経路は用途まで照合する。fetch と media の client を作る経路の用途は
// TestOutboundClientPurposes が、配送と取得の AP の client は internal/server の
// TestAPClients_CountDeliveriesApartFromFetches が、プラグインの peer の client は
// pluginPeerDepsWiring が見る。
func TestOutboundTransportIsShared(t *testing.T) {
	assertWired(t, serverPkg,
		"urlPreviewFetcher.SetTransport(s.outboundRoundTripperFor(safehttp.PurposeOther))",
		"URL プレビューが共有の Transport を使わず、同じ相手への接続を他の経路と使い回さなくなる (#3591)。プロキシの送り直し (#4291) と、用途ごとの数え方 (#4303) も効かなくなる")
	assertWired(t, serverPkg,
		"proxyService.SetTransport(s.outboundRoundTripperFor(safehttp.PurposeMedia))",
		"media proxy が共有の Transport を使わず、同じ相手への接続を他の経路と使い回さなくなる (#3591)。プロキシの送り直し (#4291) と、用途ごとの数え方 (#4303) も効かなくなる")
	assertWired(t, serverPkg,
		"remoteStatsFetcher.SetTransport(s.outboundRoundTripperFor(safehttp.PurposeFetch))",
		"リモートの利用者の統計の取得が共有の Transport を使わず、要求が数えられなくなる (#4303)")
	assertWired(t, serverPkg,
		"remoteEmojiMetaFetcher.SetTransport(s.outboundRoundTripperFor(safehttp.PurposeFetch))",
		"リモートの絵文字のメタデータの取得が共有の Transport を使わず、要求が数えられなくなる (#4303)")
	assertWired(t, serverPkg,
		"s.countAs(safehttp.PurposeOther, s.withProxyFailover(oauthDiscoveryTransport(s.config.AllowedPrivateNetworks, s.config.TestMode, s.outboundOpts()...)))",
		"OAuth の client の取得が、プロキシへの接続で失敗した要求を次のプロキシで送り直さなくなるか (#4291)、要求が数えられなくなる (#4303)")
}

// 配送は取得と別の client で送る (#4303)。DeliverProcessor に取得の client を
// 渡しても build もテストも通り、配送の件数が取得に紛れるだけになる。配送の
// client を渡していることは TestQueueProcessorSoftwareCheckersAreWired が
// 構築子の呼び出しごと照合するので、ここでは作る側を固定する。
func TestDeliverAPClientIsSeparate(t *testing.T) {
	assertWired(t, serverPkg,
		"apClient, deliverAPClient := s.apClients()",
		"配送と取得の AP の client を分けて作っていない。配送の件数が取得に紛れる (#4303)")
	assertWired(t, serverPkg,
		"deliver = activitypub.NewClient(s.outboundClient(safehttp.PurposeDeliver, apDeliverTimeout), s.config.UserAgent)",
		"配送の client が取得と同じ長い期限を使い、応答の遅い相手が配送の worker を長く塞ぐ (#4585)")
}

// 外向きの要求の数を、/metrics とログの両方へ渡す (#4303)。どちらも渡し忘れても build も
// テストも通り、その出口だけが 0 のまま (/metrics は系列が出ないまま) になる。queue role の
// /metrics は TestQueueOnlyMux_ServesMetricsWhenEnabled が中身で見る。
func TestOutboundRequestCountsAreExposed(t *testing.T) {
	assertWired(t, serverPkg,
		"wireMetricsEndpoint(s.echo, s.queueMetrics, newOutboundRequestCollector(s.outboundRequestCounter()))",
		"server role の /metrics に外向きの要求の数 (mk_outbound_requests_total) が出ない (#4303)")
	assertWired(t, serverPkg,
		"newOutboundRequestLog(s.outboundRequestCounter()).run(ctx, outboundRequestLogInterval)",
		"1 時間ごとのログが、外向きの client が足す数を読んでいない (#4303)")
}

// fetch と media の client を作る経路の用途を固定する (#4303)。用途を取り違えても build も
// テストも通り、件数が別の用途に紛れるだけで、#4304 で中継を使う用途を決める数がずれる。
// other の client はここでは見ない。other の経路を deliver などに取り違えると、その用途の
// 数に紛れるが、other は 12 か所あり、中継に載せない受け皿なので、取り違えの害は
// 数がずれることだけにとどまる (送り先は変わらない)。#4304 で用途ごとに経路を選ぶように
// なったら、other の経路も固定する。
func TestOutboundClientPurposes(t *testing.T) {
	for _, w := range []struct{ wiring, symptom string }{
		{"webfingerClient := activitypub.NewWebFingerClient(s.outboundClient(safehttp.PurposeFetch, 10*time.Second), s.config.UserAgent)",
			"WebFinger が fetch に数えられない"},
		{"attachmentProbeClient := s.outboundClient(safehttp.PurposeMedia, 10*time.Second)",
			"リモートの添付の確認が media に数えられない"},
		{"driveURLUploader := drive.NewURLUploader(s.outboundClient(safehttp.PurposeMedia, 60*time.Second), driveService, mainStreamPublisher, idGen, s.config.UserAgent, s.config.MaxFileSize, entityPacker)",
			"URL からのアップロードが media に数えられない"},
		{"corereversi.NewFederationChecker(s.redis.Default, s.outboundClient(safehttp.PurposeFetch, 10*time.Second))",
			"リバーシの相手の nodeinfo の取得が fetch に数えられない"},
		{"pluginPeers := newNodeInfoPeerLister(s.outboundClient(safehttp.PurposeFetch, peerLookupTimeout), peered)",
			"プラグインの peer の nodeinfo の取得が fetch に数えられない"},
	} {
		assertWired(t, serverPkg, w.wiring, w.symptom+" (#4303)")
	}
	assertWired(t, serverPkg,
		"apiadmin.NewEmojiImageFetcher(s.outboundClient(safehttp.PurposeMedia, 10*time.Second), driveService, s.config.UserAgent)",
		"リモートの絵文字の画像のコピーが media に数えられない (#4303)")
}
