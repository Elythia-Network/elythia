package admin

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
)

// OutboundStatus is what the server reports about its outbound routes for
// admin/outbound/status (#4358).
type OutboundStatus struct {
	Relay     OutboundRelayStatus
	Processes []OutboundProcessStatus
	// Days are the route counts of the last days, today first (UTC days).
	Days []OutboundDayCounts
}

// OutboundRelayStatus is the relay Worker part of OutboundStatus.
type OutboundRelayStatus struct {
	// Configured reports that `proxies` names the relay Worker and the relay
	// could be built.
	Configured bool
	DailyLimit int64
	// TodayCount is the number of requests sent to the relay Worker today
	// (UTC), shared by every process.
	TodayCount int64
	// Purposes are the purposes whose requests may use the relay Worker, and
	// PreferFor those of them that try it before every forward proxy
	// (#4413). Both are empty when the relay is not configured.
	Purposes  []string
	PreferFor []string
}

// OutboundProcessStatus is the state of the routes of one process.
type OutboundProcessStatus struct {
	ID        string
	Role      string
	UpdatedAt time.Time
	// Routes are in the order of `proxies`, which is the order they are
	// tried except that the purposes of OutboundRelayStatus.PreferFor try the
	// relay Worker first. Empty when no forward proxy is configured.
	Routes []OutboundRouteStatus
}

// OutboundRouteStatus is the state of one route of a process.
type OutboundRouteStatus struct {
	Name         string
	Down         bool
	DownSince    *time.Time
	RetryAt      *time.Time
	QuotaReached bool
	Disabled     bool
}

// OutboundDayCounts are the route counts of one UTC day.
type OutboundDayCounts struct {
	Date   string
	Counts []OutboundCount
}

// OutboundCount is one cell of the route counts.
type OutboundCount struct {
	Route   string
	Purpose string
	Result  string
	Count   int64
}

// OutboundMonitor reads the outbound route counts and states shared by every
// process (#4358).
type OutboundMonitor interface {
	OutboundStatus(ctx context.Context) (OutboundStatus, error)
}

// SetOutboundMonitor wires the reader of admin/outbound/status.
func (h *Handler) SetOutboundMonitor(m OutboundMonitor) { h.outboundMonitor = m }

type outboundRouteJSON struct {
	Kind         string       `json:"kind"`
	Name         string       `json:"name"`
	Down         bool         `json:"down"`
	DownSince    *jsdate.Time `json:"downSince"`
	RetryAt      *jsdate.Time `json:"retryAt"`
	QuotaReached bool         `json:"quotaReached"`
	Disabled     bool         `json:"disabled"`
}

type outboundProcessJSON struct {
	ID        string              `json:"id"`
	Role      string              `json:"role"`
	UpdatedAt jsdate.Time         `json:"updatedAt"`
	Routes    []outboundRouteJSON `json:"routes"`
}

type outboundCountJSON struct {
	Kind    string `json:"kind"`
	Route   string `json:"route"`
	Purpose string `json:"purpose"`
	Result  string `json:"result"`
	Count   int64  `json:"count"`
}

type outboundDayJSON struct {
	Date   string              `json:"date"`
	Counts []outboundCountJSON `json:"counts"`
}

type outboundStatusJSON struct {
	Relay struct {
		Configured bool  `json:"configured"`
		Disabled   bool  `json:"disabled"`
		DailyLimit int64 `json:"dailyLimit"`
		TodayCount int64 `json:"todayCount"`
		// Purposes と PreferFor は空でも [] で返す (null にしない)。
		Purposes  []string `json:"purposes"`
		PreferFor []string `json:"preferFor"`
	} `json:"relay"`
	Processes []outboundProcessJSON `json:"processes"`
	Days      []outboundDayJSON     `json:"days"`
}

// outboundRouteView splits a route name (safehttp.RouteNameProxy,
// RelayRouteName, RouteNameDirect, RouteNameNone) into the kind and the name
// shown to the administrator: the proxy's host:port, or "" for the others.
func outboundRouteView(name string) (kind, display string) {
	if addr, ok := strings.CutPrefix(name, "proxy:"); ok {
		return "proxy", addr
	}
	switch name {
	case "workers", "direct", "none":
		return name, ""
	}
	return "unknown", name
}

// OutboundStatus is admin/outbound/status (#4358): the state of the outbound
// routes of every running process, the relay Worker's daily count, and the
// counts of every outbound request by route, purpose and result for today and
// the last 7 days (UTC).
func (h *Handler) OutboundStatus(c *echo.Context) error {
	if h.outboundMonitor == nil || h.metaRepo == nil {
		slog.Error("admin/outbound/status: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	st, err := h.outboundMonitor.OutboundStatus(c.Request().Context())
	if err != nil {
		slog.Error("admin/outbound/status: read failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	m, err := h.metaRepo.Fetch()
	if err != nil || m == nil {
		slog.Error("admin/outbound/status: meta fetch failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	var out outboundStatusJSON
	out.Relay.Configured = st.Relay.Configured
	out.Relay.Disabled = m.WorkersRelayDisabled
	out.Relay.DailyLimit = st.Relay.DailyLimit
	out.Relay.TodayCount = st.Relay.TodayCount
	out.Relay.Purposes = append([]string{}, st.Relay.Purposes...)
	out.Relay.PreferFor = append([]string{}, st.Relay.PreferFor...)
	out.Processes = make([]outboundProcessJSON, len(st.Processes))
	for i, p := range st.Processes {
		routes := make([]outboundRouteJSON, len(p.Routes))
		for j, r := range p.Routes {
			kind, name := outboundRouteView(r.Name)
			routes[j] = outboundRouteJSON{
				Kind: kind, Name: name, Down: r.Down,
				DownSince: jsdate.NewTimePtr(r.DownSince), RetryAt: jsdate.NewTimePtr(r.RetryAt),
				QuotaReached: r.QuotaReached, Disabled: r.Disabled,
			}
		}
		out.Processes[i] = outboundProcessJSON{ID: p.ID, Role: p.Role, UpdatedAt: jsdate.NewTime(p.UpdatedAt), Routes: routes}
	}
	out.Days = make([]outboundDayJSON, len(st.Days))
	for i, d := range st.Days {
		counts := make([]outboundCountJSON, len(d.Counts))
		for j, ct := range d.Counts {
			kind, name := outboundRouteView(ct.Route)
			counts[j] = outboundCountJSON{Kind: kind, Route: name, Purpose: ct.Purpose, Result: ct.Result, Count: ct.Count}
		}
		out.Days[i] = outboundDayJSON{Date: d.Date, Counts: counts}
	}
	return c.JSON(http.StatusOK, out)
}

// UpdateOutboundRelay is admin/outbound/relay/update (#4358): it turns the
// relay Worker off or back on for every process (meta.workersRelayDisabled).
// While it is off, requests skip the relay and use the next route.
func (h *Handler) UpdateOutboundRelay(c *echo.Context) error {
	if h.metaRepo == nil {
		slog.Error("admin/outbound/relay/update: dependencies are not wired")
		return apierr.JSONInternalError(c)
	}
	var req struct {
		Disabled *bool `json:"disabled"`
	}
	if err := c.Bind(&req); err != nil || req.Disabled == nil {
		return apierr.JSONInvalidParam(c)
	}
	// metaRepo はキャッシュ付きで、更新すると metaUpdated を流して全部の
	// プロセスのキャッシュを捨てる。中継はキャッシュの値を要求ごとに読む。
	//
	// 変更前の値は記録のためだけに読むので、読めなくても更新は進める。
	var before any
	if m, err := h.metaRepo.Fetch(); err == nil && m != nil {
		before = m.WorkersRelayDisabled
	}
	if err := h.metaRepo.Update(map[string]any{"workersRelayDisabled": *req.Disabled}); err != nil {
		slog.Error("admin/outbound/relay/update: meta update failed", "error", err)
		return apierr.JSONInternalError(c)
	}
	h.logModeration(c, moderationlog.LogUpdateServerSettings, map[string]any{
		"before": map[string]any{"workersRelayDisabled": before},
		"after":  map[string]any{"workersRelayDisabled": *req.Disabled},
	})
	return c.NoContent(http.StatusNoContent)
}
