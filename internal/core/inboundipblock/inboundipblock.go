// Package inboundipblock decides whether an inbound delivery (a POST to an
// inbox) comes from an IP address the administrator blocked (#4340).
package inboundipblock

import (
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/model"
)

const (
	// MinIPv4Bits is the shortest IPv4 prefix a block entry may have (/16).
	MinIPv4Bits = 16
	// MinIPv6Bits is the shortest IPv6 prefix a block entry may have (/32).
	MinIPv6Bits = 32
)

// ParseEntry reads one block entry: a single address or a CIDR range. It
// returns the prefix in canonical form (an address becomes /32 or /128,
// host bits are masked off) and rejects a range wider than MinIPv4Bits /
// MinIPv6Bits.
//
// 広すぎる範囲を弾くのは、1 行の書き間違いで多くのサーバーからの受信が止まらないように
// するため。IPv4-mapped IPv6 は IPv4 に畳む (記録の側の ipnorm と同じ)。
func ParseEntry(raw string) (netip.Prefix, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Prefix{}, fmt.Errorf("empty entry")
	}
	var p netip.Prefix
	if strings.Contains(s, "/") {
		parsed, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("%q is not an IP address or a CIDR range", s)
		}
		p = parsed
	} else {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("%q is not an IP address or a CIDR range", s)
		}
		p = netip.PrefixFrom(addr, addr.BitLen())
	}
	addr := p.Addr().WithZone("")
	bits := p.Bits()
	if addr.Is4In6() {
		if bits < 96 {
			return netip.Prefix{}, fmt.Errorf("%q is wider than an IPv4-mapped range", s)
		}
		addr, bits = addr.Unmap(), bits-96
	}
	minBits := MinIPv6Bits
	if addr.Is4() {
		minBits = MinIPv4Bits
	}
	if bits < minBits {
		return netip.Prefix{}, fmt.Errorf("%q is wider than /%d", s, minBits)
	}
	return netip.PrefixFrom(addr, bits).Masked(), nil
}

// Normalize parses every entry and returns them in canonical form, without
// duplicates and in the order given. The first entry it cannot accept is
// reported as the error.
func Normalize(entries []string) ([]string, error) {
	out := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if strings.TrimSpace(e) == "" {
			continue
		}
		p, err := ParseEntry(e)
		if err != nil {
			return nil, err
		}
		s := canonicalString(p)
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	// 受信のたびに一覧を線形に照合するので、行数に上限を置く。
	if len(out) > MaxEntries {
		return nil, fmt.Errorf("%d entries, more than %d", len(out), MaxEntries)
	}
	return out, nil
}

// MaxEntries is the most entries the list may hold (after removing duplicates).
const MaxEntries = 1000

// canonicalString writes a single address without its /32 or /128.
func canonicalString(p netip.Prefix) string {
	if p.Bits() == p.Addr().BitLen() {
		return p.Addr().String()
	}
	return p.String()
}

// MetaSource reads the instance meta (repository.MetaRepository; the cached
// one, so reading it per request does not reach the database each time).
type MetaSource interface {
	Fetch() (*model.Meta, error)
}

// Checker answers whether an address is blocked, reading the list from the
// meta and reparsing it only when it changed.
type Checker struct {
	meta MetaSource

	mu       sync.Mutex
	key      string
	prefixes []netip.Prefix

	// logged は止めた受信のログを間引くための、当たった行ごとの最後に出した時刻。
	// IP ごとにすると、範囲の中で送り元を散らされたときにログも覚える数も膨らむ。
	logMu  sync.Mutex
	logged map[netip.Prefix]time.Time
	now    func() time.Time
}

// NewChecker returns a Checker reading the list from meta.
func NewChecker(meta MetaSource) *Checker {
	return &Checker{meta: meta, logged: map[netip.Prefix]time.Time{}, now: time.Now}
}

// logInterval is how often one blocked entry is logged at most.
const logInterval = time.Minute

// maxLogged bounds the entries remembered for thinning the log. The keys are
// entries of the list, so it is reached only when the list changes often.
const maxLogged = 4 * MaxEntries

// Blocked reports whether ip falls in a blocked entry. An address it cannot
// parse, an empty list, or a meta it cannot read is not blocked.
//
// 読めないときに止める側へ倒すと、DB の瞬断のあいだ全サーバーからの受信が 403 になる。
// 止めるのは管理者が書いた行に当たるときだけにする。
func (c *Checker) Blocked(ip string) bool {
	if c == nil || c.meta == nil {
		return false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	addr = addr.WithZone("").Unmap()
	m, err := c.meta.Fetch()
	if err != nil || m == nil || len(m.InboundBlockedIPs) == 0 {
		return false
	}
	for _, p := range c.compiled(m.InboundBlockedIPs) {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// compiled returns the parsed list, reparsing it only when the stored list
// changed. Entries it cannot parse are skipped (they were validated when
// saved; one written straight into the database is ignored, not fatal).
func (c *Checker) compiled(entries []string) []netip.Prefix {
	key := strings.Join(entries, "\n")
	c.mu.Lock()
	defer c.mu.Unlock()
	if key == c.key && c.prefixes != nil {
		return c.prefixes
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, e := range entries {
		if p, err := ParseEntry(e); err == nil {
			prefixes = append(prefixes, p)
		}
	}
	c.key, c.prefixes = key, prefixes
	return prefixes
}

// LogBlocked writes a log line for a refused delivery, at most once per
// logInterval for each entry of the list it matched.
func (c *Checker) LogBlocked(ip, claimedHost string) {
	if c == nil {
		return
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return
	}
	addr = addr.WithZone("").Unmap()
	entry := c.matchedEntry(addr)
	now := c.now()
	c.logMu.Lock()
	if last, ok := c.logged[entry]; ok && now.Sub(last) < logInterval {
		c.logMu.Unlock()
		return
	}
	if len(c.logged) >= maxLogged {
		// 鍵は一覧の行なので、ここに来るのは一覧を何度も書き換えたときだけ。
		// 古い行を探して回らず、まとめて忘れる (ログが1回ずつ増えるだけ)。
		clear(c.logged)
	}
	c.logged[entry] = now
	c.logMu.Unlock()
	// host は署名の keyId の申告値で、確かめていない (本文を読む前に止めるため)。
	slog.Warn("inbox: refused a delivery from a blocked IP", "ip", ip, "entry", canonicalString(entry), "claimedHost", claimedHost)
}

// matchedEntry returns the entry of the last parsed list containing addr, or
// addr itself when none does (the list changed after Blocked).
func (c *Checker) matchedEntry(addr netip.Addr) netip.Prefix {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.prefixes {
		if p.Contains(addr) {
			return p
		}
	}
	return netip.PrefixFrom(addr, addr.BitLen())
}
