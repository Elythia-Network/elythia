// Package pluginabuse hands abuse report events (a report was created or
// resolved) to the plugins that declared a handler for them (#3182).
//
// 通報を保存した後 (core/abuse の CreatedNotifier。ローカルの
// users/report-abuse と連合の Flag が合流する地点) と、モデレーターが解決を
// 書いた後 (admin/resolve-abuse-user-report) に呼ばれ、宣言したプラグインの
// 専用キューへ積む。handler を呼ぶのはキューの worker (internal/server) で、
// ここは積むだけ。通知の pluginnotify と同じ形。
package pluginabuse

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

// The event types. plugin.AbuseReportEventType と同じ文字列。
const (
	TypeCreated  = "created"
	TypeResolved = "resolved"
)

// Event is the queue payload for one delivery.
//
// **キューに残っている間に版を跨ぐことがある**ので、JSON の名前は変えない。
// 足すのはよい (古い worker は知らないキーを捨てる)。
type Event struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	ReportID     string `json:"reportId"`
	TargetUserID string `json:"targetUserId"`
	ReporterID   string `json:"reporterId"`
	Remote       bool   `json:"remote,omitempty"`
	// ResolvedAs と ResolvedBy は解決のイベントだけ。
	ResolvedAs string    `json:"resolvedAs,omitempty"`
	ResolvedBy string    `json:"resolvedBy,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// Enqueuer puts one delivery onto a plugin's own queue. 実装は queue.Client。
type Enqueuer interface {
	EnqueuePluginAbuseReport(ctx context.Context, plugin string, body []byte) error
}

// enqueueTimeout bounds one enqueue.
//
// 通報の API と連合の受信の中で同期に積むので、Redis が詰まったときに通報の
// 受け付けを長く止めないよう短く切る (通知の pluginnotify と同じ 5 秒)。
// 積めなかったイベントは届かない (ログに残す)。
const enqueueTimeout = 5 * time.Second

// Dispatcher routes abuse report events to the plugins that take them.
type Dispatcher struct {
	plugins []string
	enq     Enqueuer
	idGen   id.Generator
	now     func() time.Time
}

// New returns a dispatcher for the named plugins (the enabled ones that
// declared an abuse report handler), or nil when there is nothing to deliver.
//
// **nil を返したら配線しないこと。** 受け取るプラグインが居ない構成で、通報の
// たびにイベントを組み立てない。
func New(plugins []string, enq Enqueuer, idGen id.Generator) *Dispatcher {
	if len(plugins) == 0 || enq == nil || idGen == nil {
		return nil
	}
	return &Dispatcher{plugins: append([]string(nil), plugins...), enq: enq, idGen: idGen, now: time.Now}
}

// ReportCreated delivers a created event for report, which the caller has
// already stored.
func (d *Dispatcher) ReportCreated(ctx context.Context, report *model.AbuseUserReport) {
	if d == nil || report == nil {
		return
	}
	d.dispatch(ctx, TypeCreated, report, "", "")
}

// ReportResolved delivers a resolved event for report. resolvedAs is the
// value the moderator stored (nil when unset) and moderatorID is who resolved
// it (empty when unknown).
//
// report は解決を書く前に読んだ行でよい。載せるのは通報の ID・対象・通報者・
// 出どころだけで、どれも解決では変わらない。
func (d *Dispatcher) ReportResolved(ctx context.Context, report *model.AbuseUserReport, resolvedAs *string, moderatorID string) {
	if d == nil || report == nil {
		return
	}
	as := ""
	if resolvedAs != nil {
		as = *resolvedAs
	}
	d.dispatch(ctx, TypeResolved, report, as, moderatorID)
}

func (d *Dispatcher) dispatch(ctx context.Context, typ string, report *model.AbuseUserReport, resolvedAs, resolvedBy string) {
	// イベントを組み立てる部分 (ID の生成など) の panic も通報の処理へ漏らさない。
	// 積む部分はプラグインごとに enqueue で回収する。
	defer func() {
		if r := recover(); r != nil {
			slog.Error("plugin abuse report: building the event panicked",
				"type", typ, "report", report.ID, "panic", r)
		}
	}()
	now := d.now()
	ev := Event{
		// プラグインごとに分けない。再試行では同じ ID が届く。
		ID:           d.idGen.Generate(now),
		Type:         typ,
		ReportID:     report.ID,
		TargetUserID: report.TargetUserID,
		ReporterID:   report.ReporterID,
		// Flag で受けた通報だけが通報者のホストを持つ (ローカルの通報は nil)。
		Remote:     report.ReporterHost != nil,
		ResolvedAs: resolvedAs,
		ResolvedBy: resolvedBy,
		CreatedAt:  now,
	}
	// 文字列と bool と time.Time だけの struct なので失敗しない。
	body, _ := json.Marshal(ev)
	for _, p := range d.plugins {
		d.enqueue(ctx, p, ev, body)
	}
}

func (d *Dispatcher) enqueue(ctx context.Context, plugin string, ev Event, body []byte) {
	// **panic を通報の処理へ漏らさない。** 呼び出し元は通報を保存した後で、
	// ここで落ちると API は 500 を返し、連合の受信は再送を待つことになる。
	// プラグインごとに回収するので、1 つで落ちても残りのプラグインには積む。
	defer func() {
		if r := recover(); r != nil {
			slog.Error("plugin abuse report: enqueue panicked",
				"plugin", plugin, "type", ev.Type, "report", ev.ReportID, "id", ev.ID, "panic", r)
		}
	}()
	// 呼び出し元の ctx が先に終わっても積み終える (リクエストの終了で取りこぼ
	// さない)。上限は enqueueTimeout で別に切る。
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), enqueueTimeout)
	defer cancel()
	if err := d.enq.EnqueuePluginAbuseReport(c, plugin, body); err != nil {
		slog.Warn("plugin abuse report: enqueue failed",
			"plugin", plugin, "type", ev.Type, "report", ev.ReportID, "id", ev.ID, "err", err)
	}
}
