package admin_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/deliveryhealth"
	"github.com/elythia-network/elythia/internal/core/relayhealth"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type stubRelayHealth struct {
	report relayhealth.Report
	err    error
}

func (s *stubRelayHealth) Statuses(_ context.Context, relays []*model.Relay) (relayhealth.Report, error) {
	return s.report, s.err
}

// リレーごとに、最後に受け取った時刻・日ごとの受信・リレーへ送った配送の失敗・
// 止まったかを返す (#3059)。配送の失敗はリレーの inbox のホストで引き、日をまたいで
// 種別 x 分類で足す。記録の無いリレーも一覧に出す。
func TestRelaysHealth_ReturnsRelays(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	r1 := &model.Relay{ID: "r1", Inbox: "https://Relay.Example/inbox", Status: "accepted"}
	r2 := &model.Relay{ID: "r2", Inbox: "https://other.example/inbox", Status: "requesting"}
	h.SetRelayService(&fakeRelaySvc{retList: []*model.Relay{r1, r2}})
	tracking := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
	h.SetRelayHealthReader(&stubRelayHealth{report: relayhealth.Report{TrackingSince: &tracking, Dropped: 1, Relays: []relayhealth.RelayStatus{
		{Relay: r1, LastReceivedAt: &last, Days: []relayhealth.Day{{Date: "2026-12-06", Counts: []relayhealth.KindCount{{Kind: "Announce", Count: 5}}}, {Date: "2026-12-05", Counts: []relayhealth.KindCount{}}}, Stale: true},
	}}})
	h.SetDeliveryKindProvider(&stubDeliveryKinds{days: []deliveryhealth.KindDay{
		{Date: "2026-12-06", Failures: []deliveryhealth.KindCount{
			{Host: "relay.example", Kind: "Create/Note", Class: deliveryhealth.ClassServerError, Count: 2},
			{Host: "elsewhere.example", Kind: "Create/Note", Class: deliveryhealth.ClassServerError, Count: 9},
		}},
		{Date: "2026-12-05", Failures: []deliveryhealth.KindCount{
			{Host: "relay.example", Kind: "Create/Note", Class: deliveryhealth.ClassServerError, Count: 1},
			{Host: "relay.example", Kind: "Follow", Class: deliveryhealth.ClassClientError, Count: 1},
		}},
	}})

	rec := doPost(h.RelaysHealth, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"trackingSince":"2026-12-01T00:00:00.000Z","staleAfterDays":7,"dropped":1,"relays":[
		{"id":"r1","inbox":"https://Relay.Example/inbox","status":"accepted","lastReceivedAt":"2026-12-06T01:02:03.000Z","acceptedAt":null,
		 "received":[{"date":"2026-12-06","counts":[{"kind":"Announce","count":5}]},{"date":"2026-12-05","counts":[]}],
		 "deliveryFailures":[{"kind":"Create/Note","class":"serverError","count":3},{"kind":"Follow","class":"clientError","count":1}],
		 "stale":true},
		{"id":"r2","inbox":"https://other.example/inbox","status":"requesting","lastReceivedAt":null,"acceptedAt":null,
		 "received":[],"deliveryFailures":[],"stale":false}
	]}`, rec.Body.String())
	testutil.AssertUpstreamDates(t, rec.Body.Bytes(), "trackingSince", "lastReceivedAt")
}

// リレーの一覧を配線していない構成では空。記録の読み出しが失敗したら 500。
// object でない body は 400。
func TestRelaysHealth_UnwiredAndErrors(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	rec := doPost(h.RelaysHealth, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"trackingSince":null,"staleAfterDays":7,"dropped":0,"relays":[]}`, rec.Body.String())
	assert.Equal(t, http.StatusBadRequest, doPost(h.RelaysHealth, `[]`, adminUser).Code)

	h.SetRelayService(&fakeRelaySvc{err: errors.New("db down")})
	assert.Equal(t, http.StatusInternalServerError, doPost(h.RelaysHealth, `{}`, adminUser).Code)

	h.SetRelayService(&fakeRelaySvc{retList: []*model.Relay{{ID: "r1", Inbox: "https://r.example/inbox", Status: "accepted"}}})
	h.SetRelayHealthReader(&stubRelayHealth{err: errors.New("redis down")})
	assert.Equal(t, http.StatusInternalServerError, doPost(h.RelaysHealth, `{}`, adminUser).Code)

	h.SetRelayHealthReader(&stubRelayHealth{})
	h.SetDeliveryKindProvider(&stubDeliveryKinds{err: errors.New("redis down")})
	assert.Equal(t, http.StatusInternalServerError, doPost(h.RelaysHealth, `{}`, adminUser).Code)

	// 受信の記録も配送の記録も無い構成でも、リレーの一覧は返す。
	h2, _, _, _ := newTestHandler(t)
	h2.SetRelayService(&fakeRelaySvc{retList: []*model.Relay{{ID: "r1", Inbox: "https://r.example/inbox", Status: "accepted"}}})
	rec = doPost(h2.RelaysHealth, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"id":"r1"`)
}
