package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/elythia-network/elythia/internal/core/pluginabuse"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/plugin"
)

// pluginAbuseReports implements plugin.AbuseReports for one plugin (#3182).
type pluginAbuseReports struct {
	handler plugin.AbuseReportHandler
}

func (a *pluginAbuseReports) Handle(h plugin.AbuseReportHandler) { a.handler = h }

var errPluginAbuseReportHandlerMissing = errors.New("通報のイベント: Definition.AbuseReports を宣言していますが、AbuseReports.Handle が呼ばれていません")

// registerPluginAbuseReports runs def.AbuseReports and wires the handler to
// the plugin's queue. queue ロールでだけ呼ぶ (通知の handler と同じ)。
//
// **Handle を呼ばなかったら起動を止める。** 宣言があればキューには積むので、
// handler が無いまま動かすと、届いたイベントが全部「処理者なし」で失敗する。
func (s *Server) registerPluginAbuseReports(def plugin.Definition, pctx plugin.Context) error {
	if s.queueServer == nil {
		return fmt.Errorf("通報のイベントの handler を登録できません (queue server が未配線です)")
	}
	a := &pluginAbuseReports{}
	if err := def.AbuseReports(pctx, a); err != nil {
		return err
	}
	if a.handler == nil {
		return errPluginAbuseReportHandlerMissing
	}
	s.queueServer.Handle(queue.PluginAbuseReportTaskType(def.Name), pluginAbuseReportJobHandler(a.handler))
	return nil
}

// pluginAbuseReportJobHandler adapts the plugin's handler to the queue.
//
// handler のエラーはそのまま返す。キューが再試行する
// (queue.EnqueuePluginAbuseReport が回数と間隔を決めている)。plugin.ErrNoRetry
// を包んだものだけは再試行しない。
func pluginAbuseReportJobHandler(h plugin.AbuseReportHandler) driver.HandlerFunc {
	return func(ctx context.Context, t driver.Task) error {
		var ev pluginabuse.Event
		if err := json.Unmarshal(t.Payload(), &ev); err != nil {
			// 読めないものを積み直しても同じ。
			return fmt.Errorf("%w: 通報のイベントのジョブを読めません: %w", driver.ErrSkipRetry, err)
		}
		return pluginJobError(h(ctx, plugin.AbuseReportEvent{
			ID:           ev.ID,
			Type:         plugin.AbuseReportEventType(ev.Type),
			ReportID:     ev.ReportID,
			TargetUserID: ev.TargetUserID,
			ReporterID:   ev.ReporterID,
			Remote:       ev.Remote,
			ResolvedAs:   ev.ResolvedAs,
			ResolvedBy:   ev.ResolvedBy,
			CreatedAt:    ev.CreatedAt,
		}))
	}
}

// pluginAbuseReportPlugins returns the enabled plugins that declared an
// abuse report handler.
//
// **ロールを見ない。** 通報は API (ローカルの通報と解決) と連合の受信 (Flag)
// のどちらでも作られるので、積む側は web 専用のプロセスにも queue 専用の
// プロセスにも要る。handler を呼ぶのは queue ロールだけ。
func pluginAbuseReportPlugins(plugins []plugin.Definition, settings map[string]map[string]any) []string {
	var names []string
	for _, def := range plugins {
		if def.AbuseReports == nil || !pluginEnabled(settings[def.Name]) {
			continue
		}
		names = append(names, def.Name)
	}
	return names
}

// newPluginAbuseReportDispatcher builds the dispatcher router wires into the
// abuse report notifier and the admin handler, or nil when no enabled plugin
// takes abuse report events.
//
// **queue client が無ければ nil。** *queue.Client の nil を interface に入れると
// nil 判定をすり抜け、最初の通報で nil 参照の panic になる。
func newPluginAbuseReportDispatcher(plugins []plugin.Definition, settings map[string]map[string]any, client *queue.Client, idGen id.Generator) *pluginabuse.Dispatcher {
	if client == nil {
		return nil
	}
	return pluginabuse.New(pluginAbuseReportPlugins(plugins, settings), client, idGen)
}
