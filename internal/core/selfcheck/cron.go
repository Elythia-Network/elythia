package selfcheck

import (
	"context"
	"fmt"
	"strings"

	"github.com/elythia-network/elythia/internal/queue/cronruns"
)

// maxCronDetails bounds how many jobs the cron warning names.
const maxCronDetails = 5

// CheckCronJobs warns about periodic jobs that stopped or whose last run
// failed (#3050).
//
// **警告であって失敗ではない。** 定期の後片付けが止まっても、すぐには壊れない
// (溜まっていくだけ)。止まったと見るのは、最後に始めた時刻から 2 回分の予定を
// 過ぎても始まっていないもの (1 回の遅れは長い処理や再起動で普通に起きる)。
func CheckCronJobs(ctx context.Context, deps LocalDeps) Result {
	const name = "cron-jobs"
	if deps.CronJobs == nil {
		return skipResult(name, "未配線")
	}
	jobs, err := deps.CronJobs(ctx)
	if err != nil {
		return warnResult(name, fmt.Sprintf("定期処理の記録を読めない: %v", err),
			"Redis に接続できるか確認する")
	}
	if len(jobs) == 0 {
		return warnResult(name, "定期処理の一覧が無い",
			"queue を回すプロセス (role が all か queue) が起動していないか、起動してから一度も cron を登録できていない。そのプロセスのログを確認する")
	}
	var stale, failed []string
	for _, j := range jobs {
		if j.Stale {
			stale = append(stale, j.TaskType)
		}
		if j.Failed {
			failed = append(failed, j.TaskType)
		}
	}
	if len(stale) == 0 && len(failed) == 0 {
		return okResult(name, fmt.Sprintf("%d 件の定期処理が予定どおり動いている", len(jobs)))
	}
	var parts []string
	if len(stale) > 0 {
		parts = append(parts, "予定を 2 回過ぎても始まっていない: "+joinLimited(stale))
	}
	if len(failed) > 0 {
		parts = append(parts, "最後の回が失敗した: "+joinLimited(failed))
	}
	return warnResult(name, strings.Join(parts, " / "),
		"queue を回すプロセスが動いているか、管理画面の「ジョブキュー」の「定期処理」で最後の実行とエラーを確認する。止まっているなら、そのプロセスのログと maintenance キューの詰まりを見る")
}

func joinLimited(names []string) string {
	if len(names) <= maxCronDetails {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:maxCronDetails], ", ") + fmt.Sprintf(" ほか %d 件", len(names)-maxCronDetails)
}

// cronJobsFunc is the type of LocalDeps.CronJobs.
type cronJobsFunc = func(ctx context.Context) ([]cronruns.Status, error)
