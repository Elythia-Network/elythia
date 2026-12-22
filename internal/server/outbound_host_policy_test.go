package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/elythia-network/elythia/internal/testutil"
)

// instance の列の値を safehttp の値へ写す (#4510)。default と、列に無い値は既定。
func TestHostPolicyValuesFromTheInstanceColumns(t *testing.T) {
	for in, want := range map[string]safehttp.HostRoute{
		repository.OutboundRouteDefault: safehttp.HostRouteDefault,
		repository.OutboundRouteDirect:  safehttp.HostRouteDirect,
		repository.OutboundRouteProxy:   safehttp.HostRouteProxy,
		repository.OutboundRouteRelay:   safehttp.HostRouteRelay,
		"unknown":                       safehttp.HostRouteDefault,
	} {
		assert.Equal(t, want, hostRouteOf(in), in)
	}
	for in, want := range map[string]safehttp.HostFamily{
		repository.OutboundFamilyDefault:    safehttp.HostFamilyDefault,
		repository.OutboundFamilyIPv4:       safehttp.HostFamilyIPv4,
		repository.OutboundFamilyIPv6:       safehttp.HostFamilyIPv6,
		repository.OutboundFamilyPreferIPv4: safehttp.HostFamilyPreferIPv4,
		repository.OutboundFamilyPreferIPv6: safehttp.HostFamilyPreferIPv6,
		"dual":                              safehttp.HostFamilyDefault,
	} {
		assert.Equal(t, want, hostFamilyOf(in), in)
	}
}

// DB の無い構成では、ホストごとの設定を持たない (全部既定)。
func TestOutboundHostPolicies_NilWithoutADatabase(t *testing.T) {
	s := &Server{}
	assert.Nil(t, s.outboundHostPolicies())
}

// instance の設定が、組み立てた外向きの経路に効く (#4510)。direct のホストは
// プロキシも中継も通らず (outboundOpts の配線)、relay のホストは preferFor に
// 無い用途でも中継を先に使う (outboundRoutes の配線)。
func TestOutboundClients_UseThePerServerPolicies(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	for id, h := range map[string]string{"i_ohp_direct": "direct.example", "i_ohp_relay": "relay.example"} {
		require.NoError(t, db.Create(&model.Instance{ID: id, Host: h, FirstRetrievedAt: time.Now(), SuspensionState: model.SuspensionStateNone}).Error)
		t.Cleanup(func() { db.Exec(`DELETE FROM "instance" WHERE id = ?`, id) })
	}

	var workerHits, proxyHits, destHits atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workerHits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set(safehttp.RelayHeaderOK, "ok")
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(worker.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		destHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(dest.Close)
	_, destPort, err := net.SplitHostPort(dest.Listener.Addr().String())
	require.NoError(t, err)

	s := &Server{
		db: db,
		config: &config.Config{
			AllowedPrivateNetworks: []string{"127.0.0.1/32"},
			Proxies:                []string{proxy.URL, config.RelayRouteName},
			WorkersRelay: config.WorkersRelayOptions{
				Endpoint:   worker.URL,
				Secrets:    []string{"secret"},
				Purposes:   []string{"deliver", "fetch"},
				PreferFor:  []string{"deliver"},
				DailyLimit: 10,
			},
		},
		outboundLookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if ip := net.ParseIP(host); ip != nil {
				return []net.IPAddr{{IP: ip}}, nil
			}
			switch host {
			case "direct.example":
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			case "relay.example", "remote.example":
				return []net.IPAddr{{IP: net.ParseIP("93.184.215.14")}}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
	}
	t.Cleanup(func() { s.outboundTransport().CloseIdleConnections() })
	hp := s.outboundHostPolicies()
	require.NotNil(t, hp)
	for h, r := range map[string]string{"direct.example": repository.OutboundRouteDirect, "relay.example": repository.OutboundRouteRelay} {
		ok, err := hp.SetOutboundPolicy(h, repository.InstanceOutboundPolicy{Route: r, Family: repository.OutboundFamilyDefault})
		require.NoError(t, err)
		require.True(t, ok)
	}

	resp, err := s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get("http://direct.example:" + destPort + "/")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	assert.Equal(t, int32(1), destHits.Load(), "宛先へ直接つなぐ")
	assert.Equal(t, int32(0), proxyHits.Load())

	resp, err = s.outboundClient(safehttp.PurposeFetch, 5*time.Second).Get("https://relay.example/note")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, int32(1), workerHits.Load(), "取得でも中継を先に使う")
	assert.Equal(t, int32(0), proxyHits.Load())
}
