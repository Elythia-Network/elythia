package entitycompat

import "testing"

// アクセストークンの棚卸しは管理者だけ (#3065)。どの利用者が管理の権限を持つ
// トークンを持っているかはアカウントの機微なので、RequireModerator に緩めると
// モデレーター全員が引けるようになる。
func TestAccessTokenRoutesAreAdminOnly(t *testing.T) {
	for _, route := range []string{
		`api.POST("/admin/access-tokens/apps", adminHandler.AccessTokenApps, ` +
			`middleware.RequireAdmin(roleService), middleware.RequireScope("read:admin:account"))`,
		`api.POST("/admin/access-tokens/admin-scoped", adminHandler.AccessTokensAdminScoped, ` +
			`middleware.RequireAdmin(roleService), middleware.RequireScope("read:admin:account"))`,
	} {
		assertRouteRegisteredBy(t, "routes_admin.go", "registerAdminRoutes", route,
			"admin/access-tokens/* が 404 になる、あるいは管理者限定が外れて\n"+
				"モデレーター全員がアクセストークンの一覧を引けるようになる (#3065)")
	}
}

// 棚卸しの読み出し元が配線されていること (#3065)。無いと admin/access-tokens/* が 500。
func TestAccessTokenReaderIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"adminHandler.SetAccessTokenReader(repository.NewAccessTokenRepository(s.db))",
		"admin/access-tokens/* が 500 を返し、アクセストークンの棚卸しを管理画面で見られなくなる (#3065)")
}
