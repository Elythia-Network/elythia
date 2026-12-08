package plugintest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/plugin"
	"github.com/elythia-network/elythia/plugin/plugintest"
)

// AbuseReports で登録させた handler へ、ReportAbuse で届けられる (#3182)。
func TestReportAbuse_DeliversToRegisteredHandler(t *testing.T) {
	var got []plugin.AbuseReportEvent
	boom := errors.New("try again")
	def := plugin.Definition{
		Name: "triage", APIVersion: plugin.APIVersion,
		AbuseReports: func(ctx plugin.Context, a plugin.AbuseReports) error {
			assert.Equal(t, "triage", ctx.Name())
			a.Handle(func(_ context.Context, ev plugin.AbuseReportEvent) error {
				got = append(got, ev)
				if ev.Type == plugin.AbuseReportResolved {
					return boom
				}
				return nil
			})
			return nil
		},
	}
	h := plugintest.New(t).WithName("triage")
	h.AbuseReports(def)

	at := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	ev := plugin.AbuseReportEvent{ID: "e1", Type: plugin.AbuseReportCreated, ReportID: "r1", TargetUserID: "bob", ReporterID: "alice", CreatedAt: at}
	require.NoError(t, h.ReportAbuse(ev))
	require.NoError(t, h.ReportAbuse(ev), "同じ ID でもう一度届けられる (再試行の再現)")
	assert.ErrorIs(t, h.ReportAbuse(plugin.AbuseReportEvent{Type: plugin.AbuseReportResolved, ReportID: "r1", ResolvedAs: "accept"}), boom,
		"handler のエラーをそのまま返す")

	require.Len(t, got, 3)
	assert.Equal(t, ev, got[0], "渡したものがそのまま届く")
	assert.Equal(t, got[0].ID, got[1].ID)
	assert.NotEmpty(t, got[2].ID, "ID を省いたら連番を入れる")
	assert.False(t, got[2].CreatedAt.IsZero(), "CreatedAt を省いたら現在時刻を入れる")
}

// 宣言していないプラグインでは何もしない (呼んでも落ちない)。
func TestAbuseReports_NoDeclarationIsNoop(t *testing.T) {
	h := plugintest.New(t)
	h.AbuseReports(plugin.Definition{Name: "x", APIVersion: plugin.APIVersion, Jobs: func(plugin.Context, plugin.Jobs) error { return nil }})
}
