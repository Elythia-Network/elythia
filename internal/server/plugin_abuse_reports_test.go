package server

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/pluginabuse"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/plugin"
)

func abuseReportsDef(name string, fn plugin.AbuseReportHandler) plugin.Definition {
	return plugin.Definition{
		Name: name, APIVersion: plugin.APIVersion,
		AbuseReports: func(_ plugin.Context, a plugin.AbuseReports) error {
			if fn != nil {
				a.Handle(fn)
			}
			return nil
		},
	}
}

// 通報のイベントの handler は **queue ロールでだけ**登録する (通知と同じ)。
func TestSetupPlugins_AbuseReportHandlerIsRoleGated(t *testing.T) {
	for _, tt := range []struct {
		role config.ProcessRole
		want bool
	}{
		{config.RoleBoth, true},
		{config.RoleQueue, true},
		{config.RoleServer, false},
	} {
		t.Run(string(tt.role), func(t *testing.T) {
			s, api := newPluginTestServer(tt.role)
			d := newFakeQueueDriver()
			s.queueServer = queue.NewServer(d)
			def := abuseReportsDef("demo", func(context.Context, plugin.AbuseReportEvent) error { return nil })
			require.NoError(t, s.setupPlugins(api, []plugin.Definition{def}, noopStorage))
			_, ok := d.server.handlers["plugin:demo:_abuseReport"]
			assert.Equal(t, tt.want, ok)
		})
	}
}

// 宣言したのに Handle を呼ばなければ起動を止める。
func TestSetupPlugins_AbuseReportsWithoutHandleFails(t *testing.T) {
	s, api := newPluginTestServer(config.RoleQueue)
	s.queueServer = queue.NewServer(newFakeQueueDriver())
	err := s.setupPlugins(api, []plugin.Definition{abuseReportsDef("demo", nil)}, noopStorage)
	require.Error(t, err)
	assert.ErrorIs(t, err, errPluginAbuseReportHandlerMissing)
	assert.Contains(t, err.Error(), `plugin "demo"`)
}

func TestSetupPlugins_PropagatesAbuseReportsError(t *testing.T) {
	s, api := newPluginTestServer(config.RoleQueue)
	s.queueServer = queue.NewServer(newFakeQueueDriver())
	def := plugin.Definition{
		Name: "demo", APIVersion: plugin.APIVersion,
		AbuseReports: func(plugin.Context, plugin.AbuseReports) error { return errors.New("だめ") },
	}
	err := s.setupPlugins(api, []plugin.Definition{def}, noopStorage)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "通報のイベントの handler の登録に失敗しました")
}

func TestSetupPlugins_AbuseReportsNeedQueueServer(t *testing.T) {
	s, api := newPluginTestServer(config.RoleQueue)
	def := abuseReportsDef("demo", func(context.Context, plugin.AbuseReportEvent) error { return nil })
	err := s.setupPlugins(api, []plugin.Definition{def}, noopStorage)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "queue server が未配線")
}

// queue の job から plugin.AbuseReportEvent への写し方。handler のエラーは
// そのまま返して再試行させる。読めない payload は再試行しない。
func TestPluginAbuseReportJobHandler(t *testing.T) {
	var got plugin.AbuseReportEvent
	boom := errors.New("down")
	var ret error
	h := pluginAbuseReportJobHandler(func(_ context.Context, ev plugin.AbuseReportEvent) error {
		got = ev
		return ret
	})
	at := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	body, err := json.Marshal(pluginabuse.Event{
		ID: "e1", Type: "resolved", ReportID: "r1", TargetUserID: "bob", ReporterID: "alice",
		Remote: true, ResolvedAs: "reject", ResolvedBy: "mod1", CreatedAt: at,
	})
	require.NoError(t, err)
	task := driver.RawTask{TypeName: "plugin:demo:_abuseReport", Body: body}

	require.NoError(t, h(context.Background(), task))
	assert.Equal(t, plugin.AbuseReportEvent{
		ID: "e1", Type: plugin.AbuseReportResolved, ReportID: "r1", TargetUserID: "bob", ReporterID: "alice",
		Remote: true, ResolvedAs: "reject", ResolvedBy: "mod1", CreatedAt: at,
	}, got)

	ret = boom
	err = h(context.Background(), task)
	assert.ErrorIs(t, err, boom)
	assert.NotErrorIs(t, err, driver.ErrSkipRetry, "handler の失敗は再試行させる")

	ret = plugin.NoRetry(boom)
	err = h(context.Background(), task)
	assert.ErrorIs(t, err, driver.ErrSkipRetry, "plugin.NoRetry で包んだものは再試行しない")

	err = h(context.Background(), driver.RawTask{Body: []byte("not json")})
	assert.ErrorIs(t, err, driver.ErrSkipRetry, "読めないものは再試行しない")
}

// handler を持つプラグインにはキューを作る (worker がそこを見る)。
func TestPluginJobQueueNames_IncludesAbuseReports(t *testing.T) {
	got := pluginJobQueueNames([]plugin.Definition{
		abuseReportsDef("abuseonly", nil),
		{Name: "plain", Routes: func(plugin.Context, plugin.Router) error { return nil }},
		abuseReportsDef("disabled", nil),
	}, map[string]map[string]any{"disabled": {enabledKey: false}})
	assert.Equal(t, []string{"plugin:abuseonly"}, got)
}

func TestPluginAbuseReportPlugins(t *testing.T) {
	got := pluginAbuseReportPlugins([]plugin.Definition{
		abuseReportsDef("a", nil),
		notificationsDef("notif", nil),
		abuseReportsDef("off", nil),
		abuseReportsDef("b", nil),
	}, map[string]map[string]any{"off": {enabledKey: false}})
	assert.Equal(t, []string{"a", "b"}, got)
}

// queue client が無ければ配線しない。*queue.Client の nil を interface に
// 入れると nil 判定をすり抜け、最初の通報で panic になる。
func TestNewPluginAbuseReportDispatcher(t *testing.T) {
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	defs := []plugin.Definition{abuseReportsDef("a", nil)}
	assert.Nil(t, newPluginAbuseReportDispatcher(defs, nil, nil, idGen))
	assert.Nil(t, newPluginAbuseReportDispatcher(nil, nil, queue.NewClient(newFakeQueueDriver()), idGen),
		"受け取るプラグインが居なければ nil")
	assert.NotNil(t, newPluginAbuseReportDispatcher(defs, nil, queue.NewClient(newFakeQueueDriver()), idGen))
}
