package entitycompat

import "testing"

// 定期処理の記録 (#3050) の配線を固定する。
//
// 配線が抜けても job はそのまま動き、記録だけが黙って止まる。管理画面は
// 「一度も走っていない」、self-check は「一覧が無い」と出るだけで、どの
// テストも落ちない。
func TestCronRunsAreWired(t *testing.T) {
	for _, w := range []struct{ wiring, symptom string }{
		{"queueServer.SetCronRuns(cronRuns)", "cron の job を走らせても記録されない (#3050)"},
		{"queueScheduler.SetCronRuns(cronRuns)", "cron を登録しても一覧に載らず、記録もされない (#3050)"},
		{"s.cronRuns.Publish(context.Background())", "cron の一覧が Redis に書かれず、外した cron の記録が残り続ける (#3050)"},
		{"adminHandler.SetCronJobLister(s.cronRunStore)", "admin/queue/cron-jobs が常に空を返す (#3050)"},
		{"deps.CronJobs = s.cronRunStore.List", "admin/self-check が定期処理を見ない (#3050)"},
	} {
		assertWired(t, serverPkg, w.wiring, w.symptom)
	}
	assertWired(t, "internal/cli/diag/doctor.go",
		"deps.CronJobs = cronruns.NewStore(rdb, cfg.Redis.KeyPrefix()).List",
		"elythia doctor が定期処理を見ない (#3050)")
}

// route の登録と権限も固定する (Elythia 独自の endpoint は perm-check が見ない)。
func TestCronJobsRouteIsRegistered(t *testing.T) {
	assertRouteRegisteredBy(t, "routes_admin.go", "registerAdminRoutes",
		`api.POST("/admin/queue/cron-jobs", adminHandler.QueueCronJobs, `+
			`middleware.RequireModerator(roleService), middleware.RequireScope("read:admin:queue"))`,
		"admin/queue/cron-jobs が 404 になる、あるいは認証段が緩む (#3050)")
}
