package admin_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/api/admin"
)

type stubOutboundMonitor struct {
	st  admin.OutboundStatus
	err error
}

func (s *stubOutboundMonitor) OutboundStatus(context.Context) (admin.OutboundStatus, error) {
	return s.st, s.err
}

// 経路の状態と件数を返す。プロキシは host:port だけ、ほかの経路は種類だけで
// 名前は空。中継を止めているかは meta から返す (#4358)。
func TestOutboundStatus(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	metaRepo.Meta.WorkersRelayDisabled = true
	at := time.Date(2026, 12, 6, 1, 0, 0, 0, time.UTC)
	retry := at.Add(30 * time.Second)
	h.SetOutboundMonitor(&stubOutboundMonitor{st: admin.OutboundStatus{
		Relay: admin.OutboundRelayStatus{Configured: true, DailyLimit: 90000, TodayCount: 12, Purposes: []string{"deliver", "fetch"}, PreferFor: []string{"deliver"}},
		Processes: []admin.OutboundProcessStatus{{ID: "host/1", Role: "both", UpdatedAt: at, Routes: []admin.OutboundRouteStatus{
			{Name: "workers", Disabled: true, QuotaReached: true},
			{Name: "proxy:p.example:3128", Down: true, DownSince: &at, RetryAt: &retry},
		}}},
		Days: []admin.OutboundDayCounts{
			{Date: "2026-12-06", Counts: []admin.OutboundCount{
				{Route: "direct", Purpose: "media", Result: "response", Count: 3},
				{Route: "none", Purpose: "fetch", Result: "error", Count: 1},
				{Route: "proxy:p.example:3128", Purpose: "deliver", Result: "retried", Count: 2},
				{Route: "workers", Purpose: "deliver", Result: "response", Count: 12},
				{Route: "mystery", Purpose: "other", Result: "response", Count: 1},
			}},
			{Date: "2026-12-05", Counts: []admin.OutboundCount{}},
		},
	}})

	rec := doPost(h.OutboundStatus, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{
		"relay":{"configured":true,"disabled":true,"dailyLimit":90000,"todayCount":12,"purposes":["deliver","fetch"],"preferFor":["deliver"]},
		"processes":[{"id":"host/1","role":"both","updatedAt":"2026-12-06T01:00:00.000Z","routes":[
			{"kind":"workers","name":"","down":false,"downSince":null,"retryAt":null,"quotaReached":true,"disabled":true},
			{"kind":"proxy","name":"p.example:3128","down":true,"downSince":"2026-12-06T01:00:00.000Z","retryAt":"2026-12-06T01:00:30.000Z","quotaReached":false,"disabled":false}
		]}],
		"days":[
			{"date":"2026-12-06","counts":[
				{"kind":"direct","route":"","purpose":"media","result":"response","count":3},
				{"kind":"none","route":"","purpose":"fetch","result":"error","count":1},
				{"kind":"proxy","route":"p.example:3128","purpose":"deliver","result":"retried","count":2},
				{"kind":"workers","route":"","purpose":"deliver","result":"response","count":12},
				{"kind":"unknown","route":"mystery","purpose":"other","result":"response","count":1}
			]},
			{"date":"2026-12-05","counts":[]}
		]
	}`, rec.Body.String())
}

// 経路の無い構成 (プロセスの経路が空) でも、配列は null にしない。
func TestOutboundStatus_EmptyArrays(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	h.SetOutboundMonitor(&stubOutboundMonitor{st: admin.OutboundStatus{
		Processes: []admin.OutboundProcessStatus{{ID: "h/1", Role: "both", Routes: []admin.OutboundRouteStatus{}}},
	}})
	rec := doPost(h.OutboundStatus, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"routes":[]`)
	assert.Contains(t, rec.Body.String(), `"days":[]`)
	assert.Contains(t, rec.Body.String(), `"purposes":[]`, "中継の無い構成でも用途は null にしない (#4413)")
	assert.Contains(t, rec.Body.String(), `"preferFor":[]`)
}

// 未配線、読み出しの失敗、meta の読み出しの失敗は 500 (空を返して「何も無い」と見せない)。
func TestOutboundStatus_Errors(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	rec := doPost(h.OutboundStatus, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "未配線")

	h.SetOutboundMonitor(&stubOutboundMonitor{err: errors.New("redis down")})
	rec = doPost(h.OutboundStatus, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)

	h.SetOutboundMonitor(&stubOutboundMonitor{})
	metaRepo.FetchErr = errors.New("db down")
	rec = doPost(h.OutboundStatus, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// 中継 Worker を止める・戻すは meta.workersRelayDisabled を書く。値が無い・真偽値で
// ないときは書かない (#4358)。
func TestUpdateOutboundRelay(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)

	rec := doPost(h.UpdateOutboundRelay, `{"disabled":true}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, map[string]any{"workersRelayDisabled": true}, metaRepo.LastUpdateFields)
	assert.True(t, metaRepo.Meta.WorkersRelayDisabled)

	rec = doPost(h.UpdateOutboundRelay, `{"disabled":false}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.False(t, metaRepo.Meta.WorkersRelayDisabled)

	for name, body := range map[string]string{
		"missing": `{}`,
		"null":    `{"disabled":null}`,
		"string":  `{"disabled":"true"}`,
	} {
		metaRepo.LastUpdateFields = nil
		rec := doPost(h.UpdateOutboundRelay, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name)
		assert.Nil(t, metaRepo.LastUpdateFields, name)
	}
}
