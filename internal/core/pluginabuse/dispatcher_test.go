package pluginabuse

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

type enqueued struct {
	plugin string
	ev     Event
	// hasDeadline は積むときの ctx に期限が付いていたか。
	hasDeadline bool
	ctxErr      error
}

type fakeEnqueuer struct {
	mu    sync.Mutex
	calls []enqueued
	err   map[string]error
	panic bool
	// panicFor のプラグインへの積み込みだけ panic させる。
	panicFor map[string]bool
}

func (f *fakeEnqueuer) EnqueuePluginAbuseReport(ctx context.Context, plugin string, body []byte) error {
	if f.panic || f.panicFor[plugin] {
		panic("enqueue exploded")
	}
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil {
		return err
	}
	_, ok := ctx.Deadline()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, enqueued{plugin: plugin, ev: ev, hasDeadline: ok, ctxErr: ctx.Err()})
	return f.err[plugin]
}

func newGen(t *testing.T) id.Generator {
	t.Helper()
	g, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	return g
}

func strp(s string) *string { return &s }

func TestNew_NilWithoutPluginsOrDeps(t *testing.T) {
	g := newGen(t)
	assert.Nil(t, New(nil, &fakeEnqueuer{}, g), "受け取るプラグインが居なければ配線しない")
	assert.Nil(t, New([]string{"a"}, nil, g))
	assert.Nil(t, New([]string{"a"}, &fakeEnqueuer{}, nil))
	assert.NotNil(t, New([]string{"a"}, &fakeEnqueuer{}, g))
}

// nil の Dispatcher (受け取るプラグインが居ない構成) を呼んでも何もしない。
func TestDispatcher_NilIsNoop(t *testing.T) {
	var d *Dispatcher
	d.ReportCreated(context.Background(), &model.AbuseUserReport{ID: "r1"})
	d.ReportResolved(context.Background(), &model.AbuseUserReport{ID: "r1"}, nil, "")
}

func TestDispatcher_ReportCreated_LocalAndRemote(t *testing.T) {
	enq := &fakeEnqueuer{}
	d := New([]string{"triage", "stats"}, enq, newGen(t))
	fixed := time.Date(2026, 12, 9, 1, 2, 3, 0, time.UTC)
	d.now = func() time.Time { return fixed }

	d.ReportCreated(context.Background(), &model.AbuseUserReport{
		ID: "r1", TargetUserID: "target", ReporterID: "reporter", Comment: "secret text",
	})
	host := "remote.example"
	d.ReportCreated(context.Background(), &model.AbuseUserReport{
		ID: "r2", TargetUserID: "target", ReporterID: "remote-actor", ReporterHost: &host,
	})

	require.Len(t, enq.calls, 4, "2 件の通報を 2 つのプラグインへ")
	local := enq.calls[0].ev
	assert.Equal(t, "triage", enq.calls[0].plugin)
	assert.Equal(t, "stats", enq.calls[1].plugin)
	assert.Equal(t, TypeCreated, local.Type)
	assert.Equal(t, "r1", local.ReportID)
	assert.Equal(t, "target", local.TargetUserID)
	assert.Equal(t, "reporter", local.ReporterID)
	assert.False(t, local.Remote, "ローカルの通報")
	assert.Empty(t, local.ResolvedAs)
	assert.Empty(t, local.ResolvedBy)
	assert.True(t, fixed.Equal(local.CreatedAt))
	assert.NotEmpty(t, local.ID)
	// プラグインごとに同じイベント (同じ ID) を届ける。
	assert.Equal(t, local, enq.calls[1].ev)

	remote := enq.calls[2].ev
	assert.Equal(t, "r2", remote.ReportID)
	assert.True(t, remote.Remote, "Flag で受けた通報")
	assert.NotEqual(t, local.ID, remote.ID, "イベントごとに別の ID")
}

// 本文は載せない (プラグインは API で取りに行く)。
func TestDispatcher_DoesNotCarryTheComment(t *testing.T) {
	enq := &fakeEnqueuer{}
	d := New([]string{"triage"}, enq, newGen(t))
	var raw []byte
	d.enq = enqueuerFunc(func(_ context.Context, _ string, body []byte) error {
		raw = body
		return nil
	})
	d.ReportCreated(context.Background(), &model.AbuseUserReport{ID: "r1", Comment: "secret text", ModerationNote: "note"})
	require.NotNil(t, raw)
	assert.NotContains(t, string(raw), "secret text")
	assert.NotContains(t, string(raw), "note\"")
}

type enqueuerFunc func(ctx context.Context, plugin string, body []byte) error

func (f enqueuerFunc) EnqueuePluginAbuseReport(ctx context.Context, plugin string, body []byte) error {
	return f(ctx, plugin, body)
}

func TestDispatcher_ReportResolved(t *testing.T) {
	enq := &fakeEnqueuer{}
	d := New([]string{"triage"}, enq, newGen(t))

	host := "remote.example"
	report := &model.AbuseUserReport{ID: "r1", TargetUserID: "target", ReporterID: "reporter", ReporterHost: &host}
	d.ReportResolved(context.Background(), report, strp("reject"), "mod1")
	d.ReportResolved(context.Background(), report, nil, "mod2")

	require.Len(t, enq.calls, 2)
	ev := enq.calls[0].ev
	assert.Equal(t, TypeResolved, ev.Type)
	assert.Equal(t, "r1", ev.ReportID)
	assert.Equal(t, "target", ev.TargetUserID)
	assert.Equal(t, "reporter", ev.ReporterID)
	assert.True(t, ev.Remote)
	assert.Equal(t, "reject", ev.ResolvedAs)
	assert.Equal(t, "mod1", ev.ResolvedBy)
	// 解決し直しは別のイベント。resolvedAs を外したら空。
	again := enq.calls[1].ev
	assert.Empty(t, again.ResolvedAs)
	assert.Equal(t, "mod2", again.ResolvedBy)
	assert.NotEqual(t, ev.ID, again.ID)
}

// **1 つのプラグインへ積めなくても、他のプラグインには届け、呼び出し元へは
// 何も返さない。** 呼び出し元は保存を済ませた通報の API と連合の受信。
func TestDispatcher_EnqueueFailureIsContained(t *testing.T) {
	enq := &fakeEnqueuer{err: map[string]error{"broken": errors.New("redis down")}}
	d := New([]string{"broken", "ok"}, enq, newGen(t))
	d.ReportCreated(context.Background(), &model.AbuseUserReport{ID: "r1"})
	require.Len(t, enq.calls, 2)
	assert.Equal(t, "ok", enq.calls[1].plugin, "前のプラグインの失敗で止めない")
}

func TestDispatcher_EnqueuePanicIsContained(t *testing.T) {
	d := New([]string{"triage"}, &fakeEnqueuer{panic: true}, newGen(t))
	assert.NotPanics(t, func() {
		d.ReportCreated(context.Background(), &model.AbuseUserReport{ID: "r1"})
		d.ReportResolved(context.Background(), &model.AbuseUserReport{ID: "r1"}, nil, "")
	})
}

// **積むときは期限を付け、呼び出し元の ctx の終了では切らない。** リクエストが
// 終わった直後でも積み終え、Redis が詰まっても通報の受け付けを長く止めない。
func TestDispatcher_EnqueueOutlivesTheRequestWithABound(t *testing.T) {
	enq := &fakeEnqueuer{}
	d := New([]string{"triage"}, enq, newGen(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.ReportCreated(ctx, &model.AbuseUserReport{ID: "r1"})
	require.Len(t, enq.calls, 1)
	assert.True(t, enq.calls[0].hasDeadline, "積む処理に期限が無い")
	assert.NoError(t, enq.calls[0].ctxErr, "呼び出し元の ctx の終了で積む処理が切れている")
}

// **1 つのプラグインへの積み込みで panic しても、残りのプラグインには積む。**
func TestDispatcher_PanicForOnePluginDoesNotStopTheRest(t *testing.T) {
	enq := &fakeEnqueuer{panicFor: map[string]bool{"first": true, "third": true}}
	d := New([]string{"first", "second", "third", "fourth"}, enq, newGen(t))
	assert.NotPanics(t, func() {
		d.ReportCreated(context.Background(), &model.AbuseUserReport{ID: "r1"})
		d.ReportResolved(context.Background(), &model.AbuseUserReport{ID: "r1"}, nil, "")
	})
	var got []string
	for _, c := range enq.calls {
		got = append(got, c.plugin+":"+c.ev.Type)
	}
	assert.Equal(t, []string{"second:created", "fourth:created", "second:resolved", "fourth:resolved"}, got)
}

// panickingGen fails while the event is being built, before any enqueue.
type panickingGen struct{ id.Generator }

func (panickingGen) Generate(time.Time) string { panic("id generator failed") }

// **イベントを組み立てる途中の panic も通報の処理へ漏らさない。** 積む部分の
// 回収はプラグインごとなので、その前で落ちたものは dispatch で回収する。
func TestDispatcher_PanicWhileBuildingTheEventIsContained(t *testing.T) {
	enq := &fakeEnqueuer{}
	d := New([]string{"triage"}, enq, panickingGen{})
	assert.NotPanics(t, func() {
		d.ReportCreated(context.Background(), &model.AbuseUserReport{ID: "r1"})
		d.ReportResolved(context.Background(), &model.AbuseUserReport{ID: "r1"}, nil, "")
	})
	assert.Empty(t, enq.calls)
}
