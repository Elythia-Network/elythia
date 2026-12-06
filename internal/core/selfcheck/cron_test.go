package selfcheck

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/queue/cronruns"
)

// 止まった cron と、最後の回が失敗した cron を警告にする (#3050)。失敗でなく
// 警告にするのは、止まってもすぐには壊れないから。
func TestCheckCronJobs(t *testing.T) {
	list := func(jobs []cronruns.Status, err error) LocalDeps {
		return LocalDeps{CronJobs: func(context.Context) ([]cronruns.Status, error) { return jobs, err }}
	}
	many := make([]cronruns.Status, 7)
	for i := range many {
		many[i] = cronruns.Status{TaskType: fmt.Sprintf("job%d", i), Stale: true}
	}
	cases := map[string]struct {
		deps   LocalDeps
		status Status
		detail []string
	}{
		"unwired":   {LocalDeps{}, StatusSkip, nil},
		"read fail": {list(nil, errors.New("redis down")), StatusWarn, []string{"redis down"}},
		"no jobs":   {list(nil, nil), StatusWarn, []string{"一覧が無い"}},
		"all fine": {list([]cronruns.Status{{TaskType: "clean"}, {TaskType: "chartTick"}}, nil), StatusOK,
			[]string{"2 件"}},
		"stale and failed": {list([]cronruns.Status{{TaskType: "clean", Stale: true}, {TaskType: "chartTick", Failed: true}, {TaskType: "ok"}}, nil),
			StatusWarn, []string{"始まっていない: clean", "失敗した: chartTick"}},
		"names are capped": {list(many, nil), StatusWarn, []string{"job4", "ほか 2 件"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := CheckCronJobs(context.Background(), tc.deps)
			assert.Equal(t, "cron-jobs", got.Name)
			assert.Equal(t, tc.status, got.Status)
			for _, d := range tc.detail {
				assert.Contains(t, got.Detail, d)
			}
			if tc.status == StatusWarn {
				assert.NotEmpty(t, got.Hint, "警告には直し方を付ける")
			}
		})
	}
	got := CheckCronJobs(context.Background(), list(many, nil))
	assert.NotContains(t, got.Detail, "job5", "6 件目からは名前を出さない")
}
