package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CIDR の範囲に入る IP の組を、最後に見た順に引く。範囲の外は出さない (#4340)。
func TestFederationInboundIPRepository_ListByPrefix(t *testing.T) {
	repo := NewFederationInboundIPRepository(testDB)
	cleanupFederationInboundIP(t, "fip-a.example", "fip-b.example", "fip-c.example")
	t0 := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for i, o := range []struct{ host, ip string }{
		{"fip-a.example", "203.0.113.10"},
		{"fip-b.example", "203.0.113.200"},
		{"fip-c.example", "203.0.114.1"},
		{"fip-c.example", "2001:db8:44::1"},
	} {
		require.NoError(t, repo.RecordInboundIPs(o.host, []FederationInboundIPObservation{
			{IP: o.ip, FirstSeen: t0, LastSeen: t0.Add(time.Duration(i) * time.Hour), Count: 1},
		}))
	}

	rows, err := repo.ListByPrefix("203.0.113.0/24", 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "fip-b.example", rows[0].Host, "最後に見た順")
	assert.Equal(t, "fip-a.example", rows[1].Host)

	rows, err = repo.ListByPrefix("2001:db8:44::/48", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "2001:db8:44::1", rows[0].IP)

	rows, err = repo.ListByPrefix("203.0.113.0/24", 1)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "件数の上限を守る")

	rows, err = repo.ListByPrefix("bad\x00prefix", 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
}
