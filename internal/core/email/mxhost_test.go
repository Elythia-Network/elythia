package email

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// stubMX replaces the MX lookup for the test and counts the lookups.
func stubMX(t *testing.T, fn func(domain string) ([]*net.MX, error)) *int {
	t.Helper()
	old := lookupMXContext
	t.Cleanup(func() { lookupMXContext = old })
	n := 0
	lookupMXContext = func(_ context.Context, domain string) ([]*net.MX, error) {
		n++
		// search ドメインが付かないよう、末尾に . を付けて引くこと。
		if !strings.HasSuffix(domain, ".") {
			t.Errorf("looked up %q without a trailing dot", domain)
		}
		return fn(strings.TrimSuffix(domain, "."))
	}
	return &n
}

func mxRecords(hosts ...string) []*net.MX {
	out := make([]*net.MX, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, &net.MX{Host: h, Pref: 10})
	}
	return out
}

func notFound(domain string) error {
	return &net.DNSError{Err: "no such host", Name: domain, IsNotFound: true}
}

// 受け口のサーバー (MX のホスト名) が一覧のホストか、そのサブドメインなら拒否する
// (#4448)。MX が無いドメインは、ドメイン自体を受け口として見る (暗黙の MX)。
func TestIsBannedMxHost(t *testing.T) {
	stubMX(t, func(domain string) ([]*net.MX, error) {
		switch domain {
		case "disposable.example":
			return mxRecords("recv1.mx.example.", "recv2.mx.example."), nil
		case "mixed.example":
			return mxRecords("mail.other.example.", "RECV9.MX.EXAMPLE."), nil
		case "lookalike.example":
			return mxRecords("recv1.notmx.example."), nil
		case "nomx.mx.example":
			return nil, notFound(domain)
		case "nomx.example":
			return nil, notFound(domain)
		case "empty.example":
			return nil, nil
		case "empty.mx.example":
			return nil, nil
		case "partly-malformed.example":
			// Go は名前として不正な MX を取り除き、残りをエラーと一緒に返す。
			return mxRecords("recv.mx.example."), &net.DNSError{Err: "DNS response contained records which contain invalid names", Name: domain}
		case "timeout.mx.example":
			// IsNotFound でない DNS のエラー (時間切れなど) は、暗黙の MX として見ない。
			return nil, &net.DNSError{Err: "i/o timeout", Name: domain, IsTimeout: true}
		case "broken.example":
			return nil, errors.New("server misbehaving")
		}
		return mxRecords("mail.provider.example."), nil
	})
	hosts := []string{"mx.example"}
	for domain, want := range map[string]bool{
		"disposable.example": true,  // MX がサブドメイン
		"mixed.example":      true,  // MX のどれか 1 つ (大文字・末尾の . も揃えて比べる)
		"lookalike.example":  false, // 名前の一部が同じだけ
		"nomx.mx.example":    true,  // MX が無い: ドメイン自体が一覧のサブドメイン
		"nomx.example":       false,
		"empty.example":      false,
		"empty.mx.example":   true, // MX が空: ドメイン自体を見る
		// 不正な MX が混ざっても、返った正しいレコードは照合する。
		"partly-malformed.example": true,
		"broken.example":           false, // 引けないときは通す
		"timeout.mx.example":       false, // 時間切れでも通す (ドメイン自体が一覧に当たっても)
		"good.example":             false,
	} {
		assert.Equal(t, want, IsBannedMxHost(context.Background(), domain, hosts), domain)
	}
	// 一覧のホストそのものも当たる。
	assert.True(t, IsBannedMxHost(context.Background(), "disposable.example", []string{"recv1.mx.example"}))
}

// 一覧が空なら DNS を引かない。
func TestIsBannedMxHost_EmptyListLooksNothingUp(t *testing.T) {
	n := stubMX(t, func(string) ([]*net.MX, error) { return mxRecords("recv.mx.example."), nil })
	assert.False(t, IsBannedMxHost(context.Background(), "disposable.example", nil))
	assert.False(t, IsBannedMxHost(context.Background(), "", []string{"mx.example"}))
	assert.Zero(t, *n)
}

// 登録とメールアドレスの変更 (Validate) でも効く。外部の検査の設定に関わらない。
func TestValidate_BannedMxHost(t *testing.T) {
	stubMX(t, func(domain string) ([]*net.MX, error) {
		if domain == "disposable.example" {
			return mxRecords("recv.mx.example."), nil
		}
		return mxRecords("mail.provider.example."), nil
	})
	svc := NewService(&model.Meta{BannedEmailMxHosts: model.StringArray{"mx.example"}})
	assert.ErrorIs(t, svc.Validate(context.Background(), "a@disposable.example"), ErrBanned)
	assert.NoError(t, svc.Validate(context.Background(), "a@good.example"))
}

// 管理画面の 1 行に 1 つの入力を揃える。ホスト名になりえないものと多すぎる一覧は断る。
func TestNormalizeMxHosts(t *testing.T) {
	got, err := NormalizeMxHosts([]string{" MX.Example. ", "", "mx.example", "recv.other.example", "  ", "mx_1.example", "xn--eckwd4c7c.example"})
	require.NoError(t, err)
	assert.Equal(t, []string{"mx.example", "recv.other.example", "mx_1.example", "xn--eckwd4c7c.example"}, got)

	empty, err := NormalizeMxHosts(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)

	for _, bad := range []string{"mx example", "user@mx.example", "https://mx.example", strings.Repeat("a", 254),
		"*.mx.example", "例え.jp", "mx..example", "mx.example..", "com", "-mx.example", strings.Repeat("a", 64) + ".example"} {
		_, err := NormalizeMxHosts([]string{bad})
		assert.Error(t, err, bad)
	}
	many := make([]string, MaxBannedMxHosts+1)
	for i := range many {
		many[i] = fmt.Sprintf("h%d.example", i)
	}
	_, err = NormalizeMxHosts(many)
	assert.Error(t, err)
	_, err = NormalizeMxHosts(many[:MaxBannedMxHosts])
	assert.NoError(t, err)
}
