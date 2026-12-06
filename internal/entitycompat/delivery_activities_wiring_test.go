package entitycompat

import "testing"

// admin/federation/delivery-activities (#3060) の集計元の配線を固定する。
//
// 配線が抜けても endpoint は「集計を配線していない構成」として 200 と空の
// days を返すので、画面は「配送が無い」と読めてしまい、どのテストも落ちない。
func TestDeliveryKindProviderIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"adminHandler.SetDeliveryKindProvider(deliveryHealth)",
		"admin/federation/delivery-activities が常に空を返し、種別ごとの配送の表が「配送なし」に見える (#3060)")
}

// route の登録と権限も固定する。perm-check は upstream の golden に載っている
// endpoint だけを見るので、Elythia 独自の endpoint の認証段はここでしか守られない。
// 失敗した配送の相手を返すので、緩むとモデレーター以外にも連合の相手が見える。
func TestDeliveryActivitiesRouteIsRegistered(t *testing.T) {
	assertRouteRegisteredBy(t, "routes_admin.go", "registerAdminRoutes",
		`api.POST("/admin/federation/delivery-activities", adminHandler.FederationDeliveryActivities, `+
			`middleware.RequireModerator(roleService), middleware.RequireScope("read:admin:server-info"))`,
		"admin/federation/delivery-activities が 404 になる、あるいは認証段が緩む (#3060)")
}
