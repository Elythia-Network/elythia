package admin_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/deliveryhealth"
)

type stubDeliveryKinds struct {
	days []deliveryhealth.KindDay
	err  error
}

func (s *stubDeliveryKinds) QueryKinds(context.Context) ([]deliveryhealth.KindDay, error) {
	return s.days, s.err
}

// 種別ごとの全体と、ホストごとの失敗を日ごとに返す (#3060)。全体には host を
// 出さない。
func TestFederationDeliveryActivities_ReturnsDays(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	h.SetDeliveryKindProvider(&stubDeliveryKinds{days: []deliveryhealth.KindDay{
		{
			Date:     "2026-12-06",
			Totals:   []deliveryhealth.KindCount{{Kind: "Update/Note", Class: deliveryhealth.ClassClientError, Count: 3}},
			Failures: []deliveryhealth.KindCount{{Host: "a.example", Kind: "Update/Note", Class: deliveryhealth.ClassClientError, Count: 3}},
			Dropped:  2,

			OmittedFailures: 4,
		},
		{Date: "2026-12-05"},
	}})

	rec := doPost(h.FederationDeliveryActivities, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"days":[
		{"date":"2026-12-06","dropped":2,"omittedFailures":4,
		 "totals":[{"kind":"Update/Note","class":"clientError","count":3}],
		 "failures":[{"host":"a.example","kind":"Update/Note","class":"clientError","count":3}]},
		{"date":"2026-12-05","dropped":0,"omittedFailures":0,"totals":[],"failures":[]}
	]}`, rec.Body.String())
}

// 集計を配線していない構成では、空の一覧を返す。
func TestFederationDeliveryActivities_Unwired(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	rec := doPost(h.FederationDeliveryActivities, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"days":[]}`, rec.Body.String())
}

// 読めないときは 500 を返す (空の表で「失敗なし」と見せない)。object でない
// body は 400。
func TestFederationDeliveryActivities_Errors(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	h.SetDeliveryKindProvider(&stubDeliveryKinds{err: errors.New("redis down")})
	rec := doPost(h.FederationDeliveryActivities, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)

	rec = doPost(h.FederationDeliveryActivities, `[]`, adminUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
