package federation_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/abuse"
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

// 連合の Flag でもプラグインへ created のイベントを積み、リモートの通報と
// 分かるようにする (#3182)。**積めなくても Flag の処理は成功する** — 失敗を
// 返すと、送ってきたサーバーが再送を繰り返す。
func TestProcess_FlagHandsCreatedEventToPluginsAndIgnoresTheirFailure(t *testing.T) {
	p, repo, _ := newProcessorWithBlocking(t)
	abuseRepo := testutil.NewMockAbuseReportRepository()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	p.SetAbuseReportRepo(abuseRepo, idGen)
	enq := &failingPluginEnqueuer{}
	notifier := abuse.NewCreatedNotifier(nil, nil, nil, nil, nil)
	notifier.SetPluginObserver(pluginabuse.New([]string{"triage"}, enq, idGen))
	p.SetAbuseReportCreatedNotifier(notifier)

	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob"}
	body := []byte(`{
		"type": "Flag",
		"actor": "https://remote.example/users/alice",
		"object": "https://example.com/users/bob",
		"content": "abuse"
	}`)
	require.NoError(t, p.Process(body), "プラグインへ積めなくても Flag の処理は成功する")
	require.Len(t, abuseRepo.Reports, 1)
	require.Len(t, enq.events, 1)
	ev := enq.events[0]
	assert.Equal(t, pluginabuse.TypeCreated, ev.Type)
	assert.Contains(t, abuseRepo.Reports, ev.ReportID)
	assert.Equal(t, "bob", ev.TargetUserID)
	assert.NotEmpty(t, ev.ReporterID)
	assert.True(t, ev.Remote, "Flag で受けた通報")
}
