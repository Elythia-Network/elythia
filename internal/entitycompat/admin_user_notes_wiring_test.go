package entitycompat

import "testing"

// モデレーターの投稿の調査 (#3424) の route と配線を固定する (Elythia 独自の
// endpoint は perm-check が見ない)。ハンドラは users にあるので、登録も
// registerUsersRoutes の中にある。
func TestAdminUserNotesRouteIsRegistered(t *testing.T) {
	assertRouteRegisteredBy(t, "routes_users.go", "registerUsersRoutes",
		`api.POST("/admin/show-user-notes", usersHandler.AdminNotes, `+
			`middleware.RequireModerator(roleService), middleware.RequireScope("read:admin:show-user"))`,
		"admin/show-user-notes が 404 になる、あるいは一般の利用者がブロックを越えて投稿を読める (#3424)")
}

// 配線が抜けても一覧は返り、調べたことだけが記録されなくなる。
func TestAdminUserNotesModLogIsWired(t *testing.T) {
	assertWired(t, serverPkg, "usersHandler.SetModLog(modLogService)",
		"admin/show-user-notes で調べても、モデレーションのログに残らない (#3424)")
}
