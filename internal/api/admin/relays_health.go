package admin

import (
	"context"
	"log/slog"
	"net/http"
	"sort"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/deliveryhealth"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/relayhealth"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
	"github.com/elythia-network/elythia/internal/model"
)

// RelayHealthReader reads what each relay delivered (#3059). 実装は
// core/relayhealth.Store。
type RelayHealthReader interface {
	Statuses(ctx context.Context, relays []*model.Relay) (relayhealth.Report, error)
}

// SetRelayHealthReader wires the source of admin/relays/health.
func (h *Handler) SetRelayHealthReader(r RelayHealthReader) { h.relayHealth = r }

type relayKindCountJSON struct {
	Kind  string `json:"kind"`
	Count int64  `json:"count"`
}

type relayDayJSON struct {
	Date   string               `json:"date"`
	Counts []relayKindCountJSON `json:"counts"`
}

type relayDeliveryFailureJSON struct {
	Kind  string                      `json:"kind"`
	Class deliveryhealth.OutcomeClass `json:"class"`
	Count int64                       `json:"count"`
}

type relayHealthJSON struct {
	ID               string                     `json:"id"`
	Inbox            string                     `json:"inbox"`
	Status           string                     `json:"status"`
	LastReceivedAt   *jsdate.Time               `json:"lastReceivedAt"`
	AcceptedAt       *jsdate.Time               `json:"acceptedAt"`
	Received         []relayDayJSON             `json:"received"`
	DeliveryFailures []relayDeliveryFailureJSON `json:"deliveryFailures"`
	Stale            bool                       `json:"stale"`
}

type relaysHealthResponse struct {
	TrackingSince  *jsdate.Time      `json:"trackingSince"`
	StaleAfterDays int               `json:"staleAfterDays"`
	Dropped        int64             `json:"dropped"`
	Relays         []relayHealthJSON `json:"relays"`
}

// RelaysHealth handles POST /api/admin/relays/health (#3059): for each
// registered relay, when it last delivered, what it delivered by day and
// activity kind (today and the last 7 days, UTC), the failures of what this
// server sent to it, and whether an accepted relay stopped delivering.
//
// **Elythia 独自の endpoint。** 本家の relays/list は申請の状態しか返さず、
// 実際に届いているかが分からない。relays/list の形は変えない。
func (h *Handler) RelaysHealth(c *echo.Context) error {
	var req struct{}
	// object でない body は、ほかの endpoint と同じく 400 にする (#3330)。
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	ctx := c.Request().Context()
	out := relaysHealthResponse{StaleAfterDays: int(relayhealth.StaleAfter.Hours() / 24), Relays: []relayHealthJSON{}}
	if h.relayService == nil {
		return c.JSON(http.StatusOK, out)
	}
	relays, err := h.relayService.List(ctx)
	if err != nil {
		slog.Error("admin/relays/health: list relays failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	report := relayhealth.Report{}
	if h.relayHealth != nil {
		report, err = h.relayHealth.Statuses(ctx, relays)
		if err != nil {
			slog.Error("admin/relays/health: read receipts failed", "error", err)
			return apierr.JSONInternalError(c)
		}
	}
	var kindDays []deliveryhealth.KindDay
	if h.deliveryKinds != nil {
		kindDays, err = h.deliveryKinds.QueryKinds(ctx)
		if err != nil {
			slog.Error("admin/relays/health: read delivery failures failed", "error", err)
			return apierr.JSONInternalError(c)
		}
	}
	out.TrackingSince = jsdate.NewTimePtr(report.TrackingSince)
	out.Dropped = report.Dropped
	byID := make(map[string]relayhealth.RelayStatus, len(report.Relays))
	for _, st := range report.Relays {
		byID[st.Relay.ID] = st
	}
	for _, r := range relays {
		st := byID[r.ID]
		v := relayHealthJSON{
			ID:               r.ID,
			Inbox:            r.Inbox,
			Status:           r.Status,
			LastReceivedAt:   jsdate.NewTimePtr(st.LastReceivedAt),
			AcceptedAt:       jsdate.NewTimePtr(st.AcceptedAt),
			Received:         make([]relayDayJSON, 0, len(st.Days)),
			DeliveryFailures: relayDeliveryFailures(federation.NormalizeGateHost(r.Inbox), kindDays),
			Stale:            st.Stale,
		}
		for _, d := range st.Days {
			day := relayDayJSON{Date: d.Date, Counts: make([]relayKindCountJSON, 0, len(d.Counts))}
			for _, kc := range d.Counts {
				day.Counts = append(day.Counts, relayKindCountJSON{Kind: kc.Kind, Count: kc.Count})
			}
			v.Received = append(v.Received, day)
		}
		out.Relays = append(out.Relays, v)
	}
	return c.JSON(http.StatusOK, out)
}

// relayDeliveryFailures sums the failed deliveries to host over the read
// days by kind and class, the most first.
//
// 配送の失敗は、配送先の inbox から同じ NormalizeGateHost で取ったホストで
// 残っている (#3060)。同じ関数でリレーの inbox からホストを取って引く。
func relayDeliveryFailures(host string, days []deliveryhealth.KindDay) []relayDeliveryFailureJSON {
	out := []relayDeliveryFailureJSON{}
	if host == "" {
		return out
	}
	type key struct {
		kind  string
		class deliveryhealth.OutcomeClass
	}
	sum := map[key]int64{}
	for _, d := range days {
		for _, f := range d.Failures {
			if f.Host == host {
				sum[key{f.Kind, f.Class}] += f.Count
			}
		}
	}
	for k, n := range sum {
		out = append(out, relayDeliveryFailureJSON{Kind: k.kind, Class: k.class, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Class < out[j].Class
	})
	return out
}
