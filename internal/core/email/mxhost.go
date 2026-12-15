package email

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"
)

// MaxBannedMxHosts caps the entries of meta.bannedEmailMxHosts (#4448).
const MaxBannedMxHosts = 1000

// maxMxHostLength is the longest host name DNS allows.
const maxMxHostLength = 253

// mxLookupTimeout bounds the MX lookup of one address.
const mxLookupTimeout = 5 * time.Second

// lookupMXContext is net.DefaultResolver.LookupMX, replaced in tests.
var lookupMXContext = net.DefaultResolver.LookupMX

// NormalizeMxHosts lowercases the host names of meta.bannedEmailMxHosts,
// trims spaces and a trailing dot, and drops empty and repeated entries
// (#4448). It fails on an entry that cannot be a host name.
//
// 管理画面は 1 行に 1 つで書かせるので、空行や前後の空白が混ざる。保存の前に
// 揃えておくと、判定のたびに直さずに済み、admin/meta も揃えた形で返る。
func NormalizeMxHosts(entries []string) ([]string, error) {
	out := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		h := normalizeHost(e)
		if h == "" {
			continue
		}
		if !validMxHost(h) {
			return nil, fmt.Errorf("%q is not a host name (write ASCII letters, digits, hyphens and underscores with at least one dot, without wildcards)", truncate(e, 64))
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	if len(out) > MaxBannedMxHosts {
		return nil, fmt.Errorf("at most %d entries", MaxBannedMxHosts)
	}
	return out, nil
}

// IsBannedMxHost reports whether the mail of domain (already lowercased) is
// received by one of hosts or a subdomain of one (#4448). A domain without MX
// records receives its mail itself (RFC 5321, implicit MX), so domain itself is
// matched then. An empty hosts list looks nothing up. A failed lookup counts
// as not banned.
//
// 捨てメールのサービスには、ドメインを増やし続けても受け口のサーバーは同じ、という
// ものがある。ドメインの一覧 (bannedEmailDomains) では追いつかないので、受け口で
// 見る。DNS が引けないときは通す (一時的な不調で、普通の登録まで止めないため)。
func IsBannedMxHost(ctx context.Context, domain string, hosts []string) bool {
	if domain == "" || len(hosts) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, mxLookupTimeout)
	defer cancel()
	// 末尾に . を付けて引く。付けないと resolv.conf の search が付いた名前も引く。
	records, err := lookupMXContext(ctx, domain+".")
	// **エラーがあっても、返ったレコードは照合する。** Go は名前として不正な MX を
	// 取り除き、残りをエラーと一緒に返す。エラーだけで通すと、不正な MX を 1 本足す
	// だけで一覧をすり抜けられる。
	for _, mx := range records {
		if mx != nil && hostListed(mx.Host, hosts) {
			return true
		}
	}
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			// MX が無い (またはドメインが無い)。暗黙の MX としてドメイン自体を見る。
			return hostListed(domain, hosts)
		}
		slog.Warn("email: cannot look up MX records, accepting the address", "domain", domain, "err", err)
		return false
	}
	if len(records) == 0 {
		return hostListed(domain, hosts)
	}
	return false
}

// validMxHost reports whether h (normalized) is a host name: dot-separated
// labels of ASCII letters, digits, hyphens and underscores, at least two
// labels, at most maxMxHostLength characters.
//
// ワイルドカード (`*.`) や IDN (DNS の応答は punycode)、空のラベルは当たらないので、
// 黙って保存せずに断る。ラベル 1 つ (`com` など) は、その TLD のすべてのドメインを
// 巻き込むので断る。
func validMxHost(h string) bool {
	if len(h) > maxMxHostLength {
		return false
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			// `_` も受ける。Go の LookupMX は `_` を含む名前を有効として返す。
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

// hostListed reports whether host is one of hosts or a subdomain of one.
func hostListed(host string, hosts []string) bool {
	host = normalizeHost(host)
	if host == "" {
		return false
	}
	for _, h := range hosts {
		h = normalizeHost(h)
		if h == "" {
			continue
		}
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

func normalizeHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
