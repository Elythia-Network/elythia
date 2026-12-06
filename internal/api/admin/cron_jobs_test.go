package admin_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue/cronruns"
	"github.com/elythia-network/elythia/internal/testutil"
)

type stubCronJobs struct {
	jobs []cronruns.Status
	err  error
}

func (s *stubCronJobs) List(context.Context) ([]cronruns.Status, error) { return s.jobs, s.err }

// 定期処理ごとに、式・次の予定・最後の実行を返す (#3050)。プラグインの cron は
// プラグインの名前を添える。
func TestQueueCronJobs_ReturnsJobs(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	at := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	finished := at.Add(1500 * time.Millisecond)
	next := at.Add(24 * time.Hour)
	n := int64(3)
	h.SetCronJobLister(&stubCronJobs{jobs: []cronruns.Status{
		{TaskType: "clean", Cron: "0 0 * * *", RegisteredAt: at, NextRunAt: &next, Last: &cronruns.Run{
			StartedAt: at, FinishedAt: &finished, DurationMs: 1500, Result: cronruns.ResultSuccess,
			Processed: &n, LastSuccessAt: &finished, LastActiveAt: &finished,
		}},
		{TaskType: "plugin:demo:tick", Cron: "*/10 * * * *", RegisteredAt: at, Stale: true, Failed: true, Last: &cronruns.Run{
			StartedAt: at, Result: cronruns.ResultFailure, Error: "boom",
		}},
		{TaskType: "chartTick", Cron: "55 * * * *", RegisteredAt: at},
	}})

	rec := doPost(h.QueueCronJobs, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"timeZone":"`+zoneName()+`","jobs":[
		{"taskType":"clean","plugin":null,"cron":"0 0 * * *","registeredAt":"2026-12-06T00:00:00.000Z","nextRunAt":"2026-12-07T00:00:00.000Z","stale":false,"failed":false,
		 "last":{"startedAt":"2026-12-06T00:00:00.000Z","finishedAt":"2026-12-06T00:00:01.500Z","durationMs":1500,"result":"success","error":null,"processed":3,
		         "lastSuccessAt":"2026-12-06T00:00:01.500Z","lastActiveAt":"2026-12-06T00:00:01.500Z"}},
		{"taskType":"plugin:demo:tick","plugin":"demo","cron":"*/10 * * * *","registeredAt":"2026-12-06T00:00:00.000Z","nextRunAt":null,"stale":true,"failed":true,
		 "last":{"startedAt":"2026-12-06T00:00:00.000Z","finishedAt":null,"durationMs":0,"result":"failure","error":"boom","processed":null,"lastSuccessAt":null,"lastActiveAt":null}},
		{"taskType":"chartTick","plugin":null,"cron":"55 * * * *","registeredAt":"2026-12-06T00:00:00.000Z","nextRunAt":null,"stale":false,"failed":false,"last":null}
	]}`, rec.Body.String())
	// 日時は本家の書式で出す (#4091)。
	testutil.AssertUpstreamDates(t, rec.Body.Bytes(), "registeredAt", "nextRunAt", "startedAt", "finishedAt", "lastSuccessAt", "lastActiveAt")
}

// Redis の無い構成 (未配線) は空の一覧。読めないときは 500。object でない body は 400。
func TestQueueCronJobs_UnwiredAndErrors(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	rec := doPost(h.QueueCronJobs, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"timeZone":"`+zoneName()+`","jobs":[]}`, rec.Body.String())

	h.SetCronJobLister(&stubCronJobs{err: errors.New("redis down")})
	assert.Equal(t, http.StatusInternalServerError, doPost(h.QueueCronJobs, `{}`, adminUser).Code)
	assert.Equal(t, http.StatusBadRequest, doPost(h.QueueCronJobs, `[]`, adminUser).Code)
}

// zoneName is what the endpoint reports as the process time zone.
func zoneName() string {
	if name := time.Local.String(); name != "Local" {
		return name
	}
	return time.Now().Format("MST -07:00")
}
