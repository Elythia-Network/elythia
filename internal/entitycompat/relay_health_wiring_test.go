package entitycompat

import "testing"

// リレーからの受信の記録 (#3059) の配線を固定する。
//
// 配線が抜けても inbox の処理はそのまま動き、記録だけが黙って止まる。管理画面は
// 「届いていない」、self-check は「止まった」か「数えていない」と出るだけで、どの
// テストも落ちない。
func TestRelayHealthIsWired(t *testing.T) {
	for _, w := range []struct{ wiring, symptom string }{
		{"inboxProcessor.SetRelayReceipts(relaySvc, s.relayHealth)", "リレーからの受信が数えられない (#3059)"},
		{"relaySvc.SetAcceptedHook(s.markRelayAccepted)", "承認の直後のリレーが止まったと判定される (#3059)"},
		{`s.addStartStopper(context.Background(), "relayHealth", s.relayHealth)`, "数えた受信が Redis へ書かれない (#3059)"},
		{"adminHandler.SetRelayHealthReader(s.relayHealthStore)", "admin/relays/health の受信が常に空になる (#3059)"},
		{"deps.Relays = relayhealth.ReportFor(relaySvc.List, s.relayHealthStore)", "admin/self-check がリレーを見ない (#3059)"},
	} {
		assertWired(t, serverPkg, w.wiring, w.symptom)
	}
	assertWired(t, "internal/cli/diag/doctor.go",
		"deps.Relays = relayhealth.ReportFor(func(context.Context) ([]*model.Relay, error) { return relays.List() },\n\t\t\t\trelayhealth.NewStore(rdb, cfg.Redis.KeyPrefix()))",
		"elythia doctor がリレーを見ない (#3059)")
}

// route の登録と権限も固定する (Elythia 独自の endpoint は perm-check が見ない)。
func TestRelaysHealthRouteIsRegistered(t *testing.T) {
	assertRouteRegisteredBy(t, "routes_admin.go", "registerAdminRoutes",
		`api.POST("/admin/relays/health", adminHandler.RelaysHealth, `+
			`middleware.RequireModerator(roleService), middleware.RequireScope("read:admin:relays"))`,
		"admin/relays/health が 404 になる、あるいは認証段が緩む (#3059)")
}
