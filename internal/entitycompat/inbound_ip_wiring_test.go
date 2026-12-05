package entitycompat

import "testing"

// 署名を確かめた受信の送り元の IP を、まとめて書く仕組みが書き込めること (#4339)。
// setter で渡すので、消えても組み立ては通り、記録だけが黙って止まる。
func TestFederationInboundIPTargetIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"sigCapBuffer.SetInboundIPTarget(repository.NewFederationInboundIPRepository(s.db), metaRepo)",
		"連合の配送元の IP が記録されなくなる、あるいは IP の記録の設定 (enableIpLogging) を見なくなる (#4339)")
}

// 記録した配送元の IP を、毎日の掃除が 90 日で消すこと (#4339)。
func TestFederationInboundIPRetentionIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"cleanGenericProcessor.SetFederationInboundIPPruner(repository.NewFederationInboundIPRepository(s.db))",
		"連合の配送元の IP が永久に残る (1 人で運営しているサーバーでは個人の自宅を指すことがある、#4339)")
}

// 配送元の IP の照会は管理者だけ (#4339)。IP は 1 人で運営しているサーバーでは個人の
// 自宅を指すことがあるので、RequireModerator に緩めるとモデレーター全員が引けるように
// なる。
func TestFederationInboundIPRouteIsAdminOnly(t *testing.T) {
	assertRouteRegisteredBy(t, "routes_admin.go", "registerAdminRoutes",
		`api.POST("/admin/federation/inbound-ips", adminHandler.FederationInboundIPs, `+
			`middleware.RequireAdmin(roleService), middleware.RequireScope("read:admin:server-info"))`,
		"admin/federation/inbound-ips が 404 になる、あるいは管理者限定が外れて\n"+
			"モデレーター全員が連合の配送元の IP を引けるようになる (#4339)")
}

// 照会の読み出し元が配線されていること (#4339)。無いと admin/federation/inbound-ips が 500。
func TestFederationInboundIPReaderIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"adminHandler.SetFederationInboundIPReader(repository.NewFederationInboundIPRepository(s.db))",
		"admin/federation/inbound-ips が 500 を返し、配送元の IP を管理画面で見られなくなる (#4339)")
}

// 受信の入口が、管理者が指定した IP を断る判定を持つこと (#4340)。setter で渡すので、
// 消えても組み立ては通り、一覧に書いても何も止まらない。
func TestInboundIPBlockerIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"inboxHandler.SetInboundIPBlocker(inboundipblock.NewChecker(metaRepo))",
		"受信を止める IP の一覧に書いても、受信が止まらない (#4340)")
}
