package users_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/abuse"
	"github.com/elythia-network/elythia/internal/core/pluginabuse"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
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

// ローカルの通報でプラグインへ created のイベントを積む (#3182)。**積めなくても
// 通報は 204 で受け付ける** — 通報は保存済みで、イベントは観測にすぎない。
func TestReportAbuse_HandsCreatedEventToPluginsAndIgnoresTheirFailure(t *testing.T) {
	h, userRepo, _ := newExtraHandler(t)
	h.SetUserRepo(userRepo)
	userRepo.Users["u2"] = &model.User{ID: "u2", Username: "target"}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	enq := &failingPluginEnqueuer{}
	notifier := abuse.NewCreatedNotifier(nil, nil, nil, nil, nil)
	notifier.SetPluginObserver(pluginabuse.New([]string{"triage"}, enq, idGen))
	h.SetAbuseReportCreatedNotifier(notifier)

	rec := postExtra(h.ReportAbuse, `{"userId":"u2","comment":"spam"}`, &model.User{ID: "u1"})
	assert.Equal(t, http.StatusNoContent, rec.Code, "プラグインへ積めなくても通報は受け付ける")
	require.Len(t, enq.events, 1)
	ev := enq.events[0]
	assert.Equal(t, pluginabuse.TypeCreated, ev.Type)
	assert.NotEmpty(t, ev.ReportID)
	assert.Equal(t, "u1", ev.ReporterID)
	assert.Equal(t, "u2", ev.TargetUserID)
	assert.False(t, ev.Remote, "ローカルの通報")
}
