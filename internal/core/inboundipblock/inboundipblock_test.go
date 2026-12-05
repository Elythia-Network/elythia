package inboundipblock

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 1 つのアドレスと範囲を読み、正規の形にする。広すぎる範囲と読めない値は弾く (#4340)。
func TestParseEntry(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":            "203.0.113.7/32",
		" 203.0.113.7 ":          "203.0.113.7/32",
		"203.0.113.77/24":        "203.0.113.0/24",
		"198.51.0.0/16":          "198.51.0.0/16",
		"2001:DB8::0001":         "2001:db8::1/128",
		"2001:db8:1::/48":        "2001:db8:1::/48",
		"2001:db8::/32":          "2001:db8::/32",
		"::ffff:203.0.113.7":     "203.0.113.7/32",
		"::ffff:203.0.113.0/120": "203.0.113.0/24",
		"fe80::1%eth0":           "fe80::1/128",
	} {
		p, err := ParseEntry(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, p.String(), in)
	}
	for _, in := range []string{"", "   ", "10.0.0.0/8", "198.51.0.0/15", "2001:db8::/31", "::/0", "0.0.0.0/0", "::ffff:0.0.0.0/96", "example.com", "203.0.113.7/33", "203.0.113.300"} {
		_, err := ParseEntry(in)
		assert.Error(t, err, in)
	}
}

// 正規の形に揃え、重複と空行を落とし、順は保つ。1 つでも読めなければエラー (#4340)。
func TestNormalize(t *testing.T) {
	got, err := Normalize([]string{" 203.0.113.7 ", "", "203.0.113.77/24", "203.0.113.7/32", "2001:DB8::1", "2001:db8::1/128"})
	require.NoError(t, err)
	assert.Equal(t, []string{"203.0.113.7", "203.0.113.0/24", "2001:db8::1"}, got)

	got, err = Normalize(nil)
	require.NoError(t, err)
	assert.Equal(t, []string{}, got, "空なら空の配列 (null にしない)")

	_, err = Normalize([]string{"203.0.113.7", "10.0.0.0/8"})
	assert.ErrorContains(t, err, "10.0.0.0/8")
}

type fakeMeta struct {
	ips   []string
	err   error
	calls int
}

func (f *fakeMeta) Fetch() (*model.Meta, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &model.Meta{InboundBlockedIPs: f.ips}, nil
}

// 一覧の 1 つのアドレスと範囲に当たるものを止める。当たらないもの、読めない IP、
// 空の一覧、設定を読めないときは止めない (#4340)。
func TestChecker_Blocked(t *testing.T) {
	meta := &fakeMeta{ips: []string{"203.0.113.7", "198.51.100.0/24", "2001:db8:1::/48", "bad entry"}}
	c := NewChecker(meta)
	for ip, want := range map[string]bool{
		"203.0.113.7":        true,
		"203.0.113.8":        false,
		"198.51.100.200":     true,
		"198.51.101.1":       false,
		"2001:db8:1::abcd":   true,
		"2001:db8:2::1":      false,
		"::ffff:203.0.113.7": true,
		"not an ip":          false,
		"":                   false,
	} {
		assert.Equal(t, want, c.Blocked(ip), ip)
	}

	assert.False(t, NewChecker(&fakeMeta{}).Blocked("203.0.113.7"), "空の一覧")
	assert.False(t, NewChecker(&fakeMeta{err: errors.New("db down")}).Blocked("203.0.113.7"), "設定を読めないときは止めない")
	assert.False(t, NewChecker(nil).Blocked("203.0.113.7"))
	var nilChecker *Checker
	assert.False(t, nilChecker.Blocked("203.0.113.7"))
}

// 一覧が変わったら読み直し、変わらなければ前に読んだものを使う (#4340)。
func TestChecker_ReparsesOnlyWhenTheListChanges(t *testing.T) {
	meta := &fakeMeta{ips: []string{"203.0.113.7"}}
	c := NewChecker(meta)
	require.True(t, c.Blocked("203.0.113.7"))
	first := c.prefixes
	require.True(t, c.Blocked("203.0.113.7"))
	assert.Same(t, &first[0], &c.prefixes[0], "一覧が同じなのに読み直した")

	meta.ips = []string{"198.51.100.1"}
	assert.False(t, c.Blocked("203.0.113.7"), "一覧が変わったのに前の一覧で判定した")
	assert.True(t, c.Blocked("198.51.100.1"))
}

// 止めた受信のログは、当たった行ごとに 1 分に 1 回まで (#4340)。
func TestChecker_LogBlockedThins(t *testing.T) {
	c := NewChecker(&fakeMeta{ips: []string{"2001:db8::/32"}})
	require.True(t, c.Blocked("2001:db8::1"))
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	rng := netip.MustParsePrefix("2001:db8::/32")
	c.LogBlocked("2001:db8::1", "a.example")
	require.Equal(t, now, c.logged[rng])

	// 同じ行に当たる別の送り元は、1 分のあいだ出さず、覚える数も増やさない。
	now = now.Add(30 * time.Second)
	c.LogBlocked("2001:db8:ffff::2", "a.example")
	assert.Equal(t, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), c.logged[rng], "1 分以内に出し直した")
	assert.Len(t, c.logged, 1, "送り元ごとに覚えた")

	now = now.Add(31 * time.Second)
	c.LogBlocked("2001:db8::3", "a.example")
	assert.Equal(t, now, c.logged[rng], "1 分を過ぎたのに出さなかった")

	// 一覧に無い送り元 (Blocked の後に一覧が変わった) は、その IP を鍵にする。
	c.LogBlocked("198.51.100.9", "")
	assert.Contains(t, c.logged, netip.MustParsePrefix("198.51.100.9/32"))

	c.LogBlocked("not an ip", "")
	var nilChecker *Checker
	assert.NotPanics(t, func() { nilChecker.LogBlocked("203.0.113.7", "") })
}

// 覚える数が上限に達したら、まとめて忘れてから覚える (#4340)。
func TestChecker_LogBlockedForgetsAtTheLimit(t *testing.T) {
	c := NewChecker(&fakeMeta{})
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	for i := 0; i < maxLogged; i++ {
		c.logged[netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 32)] = now
	}
	c.LogBlocked("203.0.113.7", "")
	assert.Len(t, c.logged, 1)
	assert.Contains(t, c.logged, netip.MustParsePrefix("203.0.113.7/32"))
}

func TestNormalize_RejectsTooManyEntries(t *testing.T) {
	entries := make([]string, 0, MaxEntries+1)
	for i := 0; i <= MaxEntries; i++ {
		entries = append(entries, netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}).String())
	}
	_, err := Normalize(entries)
	require.Error(t, err)
	_, err = Normalize(append(entries[:MaxEntries:MaxEntries], entries[0]))
	assert.NoError(t, err, "重複は数えない")
}
