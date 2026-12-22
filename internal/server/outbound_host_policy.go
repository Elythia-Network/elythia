package server

import (
	"log/slog"

	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/safehttp"
)

// outboundHostPolicies returns the cache of the per-server outbound route and
// address family (#4510), loaded once when it is first asked for, or nil when
// the server has no database.
//
// 外向きの Transport を組む前に要るので、キャッシュの無効化の配線
// (wireCacheInvalidation) を待たずに作る。最初に 1 回読んでおき、起動の直後の
// 要求が既定の経路で出ないようにする。読めなければ空 (全部既定) で動き、10 秒後
// (outboundPolicyRetry) の引きで裏から読み直す。
func (s *Server) outboundHostPolicies() *repository.CachedInstanceOutboundPolicies {
	s.outboundHostPoliciesOnce.Do(func() {
		if s.db == nil {
			return
		}
		c := repository.NewCachedInstanceOutboundPolicies(s.db)
		if err := c.Refresh(); err != nil {
			slog.Warn("outbound: cannot load the per-server routes; using the server-wide settings until they load", "error", err)
		}
		s.outboundHostPoliciesV = c
	})
	return s.outboundHostPoliciesV
}

// outboundHostPolicyOption returns the safehttp option of the per-server
// policies, a no-op without a database.
func (s *Server) outboundHostPolicyOption() safehttp.Option {
	c := s.outboundHostPolicies()
	if c == nil {
		return safehttp.WithHostPolicies(nil)
	}
	return safehttp.WithHostPolicies(instanceHostPolicies{c: c})
}

// instanceHostPolicies adapts the cache to safehttp.HostPolicies.
type instanceHostPolicies struct {
	c *repository.CachedInstanceOutboundPolicies
}

// HostPolicy implements safehttp.HostPolicies.
func (p instanceHostPolicies) HostPolicy(host string) safehttp.HostPolicy {
	v, ok := p.c.Lookup(host)
	if !ok {
		return safehttp.HostPolicy{}
	}
	return safehttp.HostPolicy{Route: hostRouteOf(v.Route), Family: hostFamilyOf(v.Family)}
}

func hostRouteOf(s string) safehttp.HostRoute {
	switch s {
	case repository.OutboundRouteDirect:
		return safehttp.HostRouteDirect
	case repository.OutboundRouteProxy:
		return safehttp.HostRouteProxy
	case repository.OutboundRouteRelay:
		return safehttp.HostRouteRelay
	}
	return safehttp.HostRouteDefault
}

func hostFamilyOf(s string) safehttp.HostFamily {
	switch s {
	case repository.OutboundFamilyIPv4:
		return safehttp.HostFamilyIPv4
	case repository.OutboundFamilyIPv6:
		return safehttp.HostFamilyIPv6
	case repository.OutboundFamilyPreferIPv4:
		return safehttp.HostFamilyPreferIPv4
	case repository.OutboundFamilyPreferIPv6:
		return safehttp.HostFamilyPreferIPv6
	}
	return safehttp.HostFamilyDefault
}
