package admin

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/cronruns"
)

// CronJobLister reads the registered cron jobs and their last runs (#3050).
// 実装は queue/cronruns.Store。
type CronJobLister interface {
	List(ctx context.Context) ([]cronruns.Status, error)
}

// SetCronJobLister wires the source of admin/queue/cron-jobs.
func (h *Handler) SetCronJobLister(l CronJobLister) { h.cronJobs = l }

type cronRunJSON struct {
	StartedAt     jsdate.Time  `json:"startedAt"`
	FinishedAt    *jsdate.Time `json:"finishedAt"`
	DurationMs    int64        `json:"durationMs"`
	Result        string       `json:"result"`
	Error         *string      `json:"error"`
	Processed     *int64       `json:"processed"`
	LastSuccessAt *jsdate.Time `json:"lastSuccessAt"`
	LastActiveAt  *jsdate.Time `json:"lastActiveAt"`
}

type cronJobJSON struct {
	TaskType     string       `json:"taskType"`
	Plugin       *string      `json:"plugin"`
	Cron         string       `json:"cron"`
	RegisteredAt jsdate.Time  `json:"registeredAt"`
	NextRunAt    *jsdate.Time `json:"nextRunAt"`
	Stale        bool         `json:"stale"`
	Failed       bool         `json:"failed"`
	Last         *cronRunJSON `json:"last"`
}

type cronJobsResponse struct {
	// TimeZone は cron の式を読む時刻帯 (このプロセスの TZ)。queue を回す
	// プロセスと同じ設定で動かしている前提で出す。
	TimeZone string        `json:"timeZone"`
	Jobs     []cronJobJSON `json:"jobs"`
}

// QueueCronJobs handles POST /api/admin/queue/cron-jobs (#3050): every
// registered cron job with its last run, the next fire, and whether it
// stopped or its last run failed.
//
// **Elythia 独自の endpoint。** 本家にも Elythia にも、定期処理が最後にいつ
// 走ったかを見る口が無かった。
func (h *Handler) QueueCronJobs(c *echo.Context) error {
	var req struct{}
	// object でない body は、ほかの endpoint と同じく 400 にする (#3330)。
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	out := cronJobsResponse{TimeZone: localZoneName(time.Now(), time.Local), Jobs: []cronJobJSON{}}
	if h.cronJobs == nil {
		// Redis が無い構成では記録が無い。
		return c.JSON(http.StatusOK, out)
	}
	jobs, err := h.cronJobs.List(c.Request().Context())
	if err != nil {
		slog.Error("admin/queue/cron-jobs: read failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	for _, j := range jobs {
		v := cronJobJSON{
			TaskType:     j.TaskType,
			Cron:         j.Cron,
			RegisteredAt: jsdate.NewTime(j.RegisteredAt),
			NextRunAt:    jsdate.NewTimePtr(j.NextRunAt),
			Stale:        j.Stale,
			Failed:       j.Failed,
		}
		if rest, ok := strings.CutPrefix(j.TaskType, queue.PluginQueuePrefix); ok {
			name, _, _ := strings.Cut(rest, ":")
			v.Plugin = &name
		}
		if r := j.Last; r != nil {
			run := &cronRunJSON{
				StartedAt:     jsdate.NewTime(r.StartedAt),
				FinishedAt:    jsdate.NewTimePtr(r.FinishedAt),
				DurationMs:    r.DurationMs,
				Result:        r.Result,
				Processed:     r.Processed,
				LastSuccessAt: jsdate.NewTimePtr(r.LastSuccessAt),
				LastActiveAt:  jsdate.NewTimePtr(r.LastActiveAt),
			}
			if r.Error != "" {
				msg := r.Error
				run.Error = &msg
			}
			v.Last = run
		}
		out.Jobs = append(out.Jobs, v)
	}
	return c.JSON(http.StatusOK, out)
}

// localZoneName names loc, which the handler passes as the process time zone.
// TZ を設定せず /etc/localtime で動かすと time.Local の名前は "Local" になり
// 意味を持たないので、そのときは略称とオフセット ("JST +09:00") を返す。
// zone を引数で受けるのは、テストが time.Local を書き換えずに済むようにするため
// (書き換えると database/sql の後片付けの goroutine と競合する。#4368)。
func localZoneName(now time.Time, loc *time.Location) string {
	if name := loc.String(); name != "Local" {
		return name
	}
	return now.In(loc).Format("MST -07:00")
}
