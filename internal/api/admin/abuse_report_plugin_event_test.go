package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/pluginabuse"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// failingPluginEnqueuer records the abuse report events and fails every
// enqueue, like a job queue whose Redis is down.
type failingPluginEnqueuer struct{ events []pluginabuse.Event }

func (f *failingPluginEnqueuer) EnqueuePluginAbuseReport(_ context.Context, _ string, body []byte) error {
	var ev pluginabuse.Event
	if err := json.Unmarshal(body, &ev); err != nil {
		return err
	}
	f.events = append(f.events, ev)
	return errors.New("redis down")
}

// 通報の解決でプラグインへ resolved のイベントを積む (#3182)。解決の結果と
// 解決したモデレーターを載せる。**積めなくても解決は 204 で終わる。**
func TestResolveAbuseReport_HandsResolvedEventToPluginsAndIgnoresTheirFailure(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	abuseRepo := testutil.NewMockAbuseReportRepository()
	host := "remote.example"
	abuseRepo.Reports["r1"] = &model.AbuseUserReport{ID: "r1", TargetUserID: "bob", ReporterID: "alice", ReporterHost: &host}
	h.SetAbuseRepo(abuseRepo)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	enq := &failingPluginEnqueuer{}
	h.SetAbuseReportResolvedObserver(pluginabuse.New([]string{"triage"}, enq, idGen))

	rec := doPost(h.ResolveAbuseReport, `{"reportId":"r1","resolvedAs":"accept"}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code, "プラグインへ積めなくても解決は終わる")
	assert.True(t, abuseRepo.Reports["r1"].Resolved)
	require.Len(t, enq.events, 1)
	ev := enq.events[0]
	assert.Equal(t, pluginabuse.TypeResolved, ev.Type)
	assert.Equal(t, "r1", ev.ReportID)
	assert.Equal(t, "bob", ev.TargetUserID)
	assert.Equal(t, "alice", ev.ReporterID)
	assert.True(t, ev.Remote)
	assert.Equal(t, "accept", ev.ResolvedAs)
	assert.Equal(t, adminUser.ID, ev.ResolvedBy)

	// resolvedAs を外して解決し直すと、空の resolvedAs でもう一度届く。
	rec = doPost(h.ResolveAbuseReport, `{"reportId":"r1"}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Len(t, enq.events, 2)
	assert.Empty(t, enq.events[1].ResolvedAs)
	assert.NotEqual(t, ev.ID, enq.events[1].ID)
}

// 解決しなかったもの (存在しない通報、不正な resolvedAs) は積まない。
func TestResolveAbuseReport_UnresolvedIsNotHandedToPlugins(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	abuseRepo := testutil.NewMockAbuseReportRepository()
	abuseRepo.Reports["r1"] = &model.AbuseUserReport{ID: "r1"}
	h.SetAbuseRepo(abuseRepo)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	enq := &failingPluginEnqueuer{}
	h.SetAbuseReportResolvedObserver(pluginabuse.New([]string{"triage"}, enq, idGen))

	assert.Equal(t, http.StatusNotFound, doPost(h.ResolveAbuseReport, `{"reportId":"nope"}`, adminUser).Code)
	assert.Equal(t, http.StatusBadRequest, doPost(h.ResolveAbuseReport, `{"reportId":"r1","resolvedAs":"maybe"}`, adminUser).Code)
	assert.Empty(t, enq.events)
}
