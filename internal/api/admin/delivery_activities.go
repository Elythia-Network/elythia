package admin

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/deliveryhealth"
)

// DeliveryKindProvider exposes the per-day delivery counts by activity kind
// (#3060). 実装は core/deliveryhealth.Service。
type DeliveryKindProvider interface {
	QueryKinds(ctx context.Context) ([]deliveryhealth.KindDay, error)
}

// SetDeliveryKindProvider wires the source of admin/federation/delivery-activities.
func (h *Handler) SetDeliveryKindProvider(p DeliveryKindProvider) { h.deliveryKinds = p }

type deliveryKindTotalJSON struct {
	Kind  string                      `json:"kind"`
	Class deliveryhealth.OutcomeClass `json:"class"`
	Count int64                       `json:"count"`
}

type deliveryKindFailureJSON struct {
	Host  string                      `json:"host"`
	Kind  string                      `json:"kind"`
	Class deliveryhealth.OutcomeClass `json:"class"`
	Count int64                       `json:"count"`
}

type deliveryKindDayJSON struct {
	Date     string                    `json:"date"`
	Totals   []deliveryKindTotalJSON   `json:"totals"`
	Failures []deliveryKindFailureJSON `json:"failures"`
	Dropped  int64                     `json:"dropped"`
	// OmittedFailures は 1 日の上限 (deliveryhealth.MaxFailuresPerDay) を超えて
	// 返さなかった失敗の行の数。
	OmittedFailures int `json:"omittedFailures"`
}

type deliveryActivitiesResponse struct {
	Days []deliveryKindDayJSON `json:"days"`
}

// FederationDeliveryActivities handles POST
// /api/admin/federation/delivery-activities (#3060): the delivery results of
// today and the last 7 days (UTC) by activity kind and class, and the failed
// ones by host as well.
//
// **Elythia 独自の endpoint。** delivery-health (#2461) は分ごとのバケットを最大
// 1 時間で読むので、1 日に数十件の失敗はほとんど見えず、どの activity が
// 落ちたかも分からない。再試行せずに捨てる clientError が、特定の種別だけ
// 弾く相手として見えるようにする。
func (h *Handler) FederationDeliveryActivities(c *echo.Context) error {
	var req struct{}
	// object でない body は、ほかの endpoint と同じく 400 にする (#3330)。
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	out := deliveryActivitiesResponse{Days: []deliveryKindDayJSON{}}
	if h.deliveryKinds == nil {
		// 集計を配線していない構成では「データが無い」を返す (delivery-health と同じ)。
		return c.JSON(http.StatusOK, out)
	}
	days, err := h.deliveryKinds.QueryKinds(c.Request().Context())
	if err != nil {
		slog.Error("admin/federation/delivery-activities: read failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	for _, d := range days {
		day := deliveryKindDayJSON{
			Date:     d.Date,
			Totals:   make([]deliveryKindTotalJSON, 0, len(d.Totals)),
			Failures: make([]deliveryKindFailureJSON, 0, len(d.Failures)),
			Dropped:  d.Dropped,

			OmittedFailures: d.OmittedFailures,
		}
		for _, t := range d.Totals {
			day.Totals = append(day.Totals, deliveryKindTotalJSON{Kind: t.Kind, Class: t.Class, Count: t.Count})
		}
		for _, f := range d.Failures {
			day.Failures = append(day.Failures, deliveryKindFailureJSON{Host: f.Host, Kind: f.Kind, Class: f.Class, Count: f.Count})
		}
		out.Days = append(out.Days, day)
	}
	return c.JSON(http.StatusOK, out)
}
