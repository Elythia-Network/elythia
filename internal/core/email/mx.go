package email

import (
	"context"
	"errors"
	"log/slog"
	"net"
)

// CheckMX returns ErrMX if domain has no MX record (or does not exist). A
// failed lookup passes.
//
// net の resolver は、MX の無いドメインに空の一覧ではなく IsNotFound の DNSError を
// 返す。それ以外のエラーは DNS の一時的な不調などなので、登録を止めずに通す。
func CheckMX(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, mxLookupTimeout)
	defer cancel()
	// 末尾の . は IsBannedMxHost と同じ理由 (resolv.conf の search を引かない)。
	records, err := lookupMXContext(ctx, domain+".")
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return ErrMX
		}
		slog.Warn("email: cannot look up MX records, accepting the address", "domain", domain, "err", err)
		return nil
	}
	if len(records) == 0 {
		return ErrMX
	}
	return nil
}
