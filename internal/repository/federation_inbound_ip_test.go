package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cleanupFederationInboundIP(t *testing.T, hosts ...string) {
	t.Helper()
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "federation_inbound_ip" WHERE "host" IN ?`, hosts) })
	require.NoError(t, testDB.Exec(`DELETE FROM "federation_inbound_ip" WHERE "host" IN ?`, hosts).Error)
}

// 新しい組は入れ、知っている組は、最後の時刻を新しい方に、初めての時刻を古い方に
// して、回数を足す (#4339)。古い観測で新しい値を戻さない。
func TestFederationInboundIPRepository_RecordMerges(t *testing.T) {
	repo := NewFederationInboundIPRepository(testDB)
	cleanupFederationInboundIP(t, "fii-a.example")
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	require.NoError(t, repo.RecordInboundIPs("fii-a.example", []FederationInboundIPObservation{
		{IP: "203.0.113.1", FirstSeen: t0, LastSeen: t0.Add(time.Hour), Count: 3},
		{IP: "203.0.113.2", FirstSeen: t0, LastSeen: t0, Count: 1},
		{IP: "", FirstSeen: t0, LastSeen: t0, Count: 1},
		{IP: "203.0.113.3", FirstSeen: t0, LastSeen: t0, Count: 0},
	}))
	// 遅れて届いた古い窓の観測と、新しい窓の観測。
	require.NoError(t, repo.RecordInboundIPs("fii-a.example", []FederationInboundIPObservation{
		{IP: "203.0.113.1", FirstSeen: t0.Add(-time.Hour), LastSeen: t0.Add(30 * time.Minute), Count: 2},
	}))
	// 新しい窓の観測は、初めての時刻を新しくしない。
	require.NoError(t, repo.RecordInboundIPs("fii-a.example", []FederationInboundIPObservation{
		{IP: "203.0.113.1", FirstSeen: t0.Add(10 * time.Minute), LastSeen: t0.Add(20 * time.Minute), Count: 1},
	}))
	require.NoError(t, repo.RecordInboundIPs("fii-a.example", nil))
	require.NoError(t, repo.RecordInboundIPs("", []FederationInboundIPObservation{{IP: "203.0.113.9", FirstSeen: t0, LastSeen: t0, Count: 1}}))

	rows, err := repo.ListByHost("fii-a.example", 10)
	require.NoError(t, err)
	require.Len(t, rows, 2, "空の IP と回数 0 の観測は書かない")
	assert.Equal(t, "203.0.113.1", rows[0].IP, "最後に見た順")
	assert.Equal(t, int64(6), rows[0].Count)
	assert.True(t, rows[0].FirstSeenAt.Equal(t0.Add(-time.Hour)), "初めての時刻は古い方: %v", rows[0].FirstSeenAt)
	assert.True(t, rows[0].LastSeenAt.Equal(t0.Add(time.Hour)), "最後の時刻は新しい方: %v", rows[0].LastSeenAt)
	assert.Equal(t, "203.0.113.2", rows[1].IP)
}

// IP から、同じ IP を使ったホストを、最後に見た順に引く。件数の上限を守る (#4339)。
func TestFederationInboundIPRepository_ListByIP(t *testing.T) {
	repo := NewFederationInboundIPRepository(testDB)
	cleanupFederationInboundIP(t, "fii-b1.example", "fii-b2.example", "fii-b3.example")
	t0 := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for i, h := range []string{"fii-b1.example", "fii-b2.example", "fii-b3.example"} {
		require.NoError(t, repo.RecordInboundIPs(h, []FederationInboundIPObservation{
			{IP: "198.51.100.44", FirstSeen: t0, LastSeen: t0.Add(time.Duration(i) * time.Hour), Count: 1},
		}))
	}
	rows, err := repo.ListByIP("198.51.100.44", 2)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "fii-b3.example", rows[0].Host)
	assert.Equal(t, "fii-b2.example", rows[1].Host)

	rows, err = repo.ListByIP("198.51.100.45", 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
	rows, err = repo.ListByIP("bad\x00ip", 10)
	require.NoError(t, err, "列に入りえない値はエラーにせず空を返す")
	assert.Empty(t, rows)
	rows, err = repo.ListByHost("bad\x00host", 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// 最後に見てから期限を過ぎた組だけを消す (#4339)。
func TestFederationInboundIPRepository_DeleteLastSeenBefore(t *testing.T) {
	repo := NewFederationInboundIPRepository(testDB)
	cleanupFederationInboundIP(t, "fii-c.example")
	now := time.Now()
	require.NoError(t, repo.RecordInboundIPs("fii-c.example", []FederationInboundIPObservation{
		{IP: "203.0.113.10", FirstSeen: now.Add(-100 * 24 * time.Hour), LastSeen: now.Add(-91 * 24 * time.Hour), Count: 1},
		// 初めて見たのは古いが、今も使っている組は残る。
		{IP: "203.0.113.11", FirstSeen: now.Add(-100 * 24 * time.Hour), LastSeen: now, Count: 1},
	}))
	n, err := repo.DeleteLastSeenBefore(now.Add(-90 * 24 * time.Hour))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(1))
	rows, err := repo.ListByHost("fii-c.example", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "203.0.113.11", rows[0].IP)
}
