package plugintest

import (
	"context"
	"fmt"
	"time"

	"github.com/elythia-network/elythia/plugin"
)

// fakeAbuseReports records the handler the plugin registers (#3182).
type fakeAbuseReports struct{ h *Harness }

func (a *fakeAbuseReports) Handle(fn plugin.AbuseReportHandler) {
	a.h.mu.Lock()
	defer a.h.mu.Unlock()
	a.h.abuseReportHandler = fn
}

// AbuseReports runs the definition's [plugin.Definition.AbuseReports]
// callback, so [Harness.ReportAbuse] can deliver to the handler it registers.
//
// 本番と同じく、宣言したのに Handle を呼ばなければテストを落とす (本番は
// 起動に失敗する)。
func (h *Harness) AbuseReports(def plugin.Definition) {
	h.t.Helper()
	h.applyMigrations(def)
	h.noteJobs(def)

	if def.AbuseReports == nil {
		return
	}
	if err := def.AbuseReports(h.Context(), &fakeAbuseReports{h: h}); err != nil {
		h.t.Fatalf("plugintest: AbuseReports に失敗しました: %v", err)
	}
	h.mu.Lock()
	registered := h.abuseReportHandler != nil
	h.mu.Unlock()
	if !registered {
		h.t.Fatalf("plugintest: Definition.AbuseReports を宣言していますが、AbuseReports.Handle が呼ばれていません")
	}
}

// ReportAbuse delivers ev to the handler registered through
// [Harness.AbuseReports] and returns what the handler returned.
//
// Type と ReportID は必須 (本番では必ず入る)。ID が空なら連番を、CreatedAt が
// ゼロなら現在時刻を入れる。同じ ID で 2 回呼べば、再試行で同じイベントが
// もう一度届いた場合を試せる。通報の中身は持たないので、handler が読み直す
// `admin/abuse-user-reports` などは [Harness.WithAPI] の偽物で返す。
func (h *Harness) ReportAbuse(ev plugin.AbuseReportEvent) error {
	h.t.Helper()
	fn, ev, err := h.prepareReportAbuse(ev)
	if err != nil {
		h.t.Fatal(err)
	}
	return fn(context.Background(), ev)
}

// prepareReportAbuse は ReportAbuse から切り出した部分 (prepareNotify と同じ理由)。
func (h *Harness) prepareReportAbuse(ev plugin.AbuseReportEvent) (plugin.AbuseReportHandler, plugin.AbuseReportEvent, error) {
	h.mu.Lock()
	fn := h.abuseReportHandler
	h.abuseReportSeq++
	seq := h.abuseReportSeq
	h.mu.Unlock()
	if fn == nil {
		return nil, ev, fmt.Errorf("plugintest: AbuseReports.Handle が登録されていません (先に Harness.AbuseReports を呼ぶこと)")
	}
	if ev.Type == "" {
		return nil, ev, fmt.Errorf("plugintest: AbuseReportEvent.Type が空です")
	}
	if ev.ReportID == "" {
		return nil, ev, fmt.Errorf("plugintest: AbuseReportEvent.ReportID が空です (本番では必ず入ります)")
	}
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("abuse-report-%d", seq)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now()
	}
	return fn, ev, nil
}
