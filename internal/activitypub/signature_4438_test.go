package activitypub

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signWith signs the signing string built for headers (with parsed's
// created / expires) and sets the Signature header carrying extraParams.
func signWith(t *testing.T, req *http.Request, key *PrivateKey, headers []string, parsed *ParsedSignature, extraParams string) {
	t.Helper()
	signingString, err := buildSigningString(req, headers, parsed)
	require.NoError(t, err)
	rsaKey, err := ParseRSAPrivateKey(key.PrivatePEM)
	require.NoError(t, err)
	hashed := sha256.Sum256([]byte(signingString))
	sig, err := rsa.SignPKCS1v15(nil, rsaKey, crypto.SHA256, hashed[:])
	require.NoError(t, err)
	hs := strings.Join(headers, " ")
	req.Header.Set("Signature", `keyId="`+key.KeyID+`",algorithm="hs2019",`+extraParams+`headers="`+hs+`",signature="`+base64.StdEncoding.EncodeToString(sig)+`"`)
}

// 同じ名前のヘッダーが複数あれば、値を出てきた順に ", " でつないで署名の対象にする
// (Cavage draft 12 の 2.3、#4438)。最初の値だけを使うと、相手の署名と合わない。
func TestBuildSigningString_JoinsRepeatedHeaders(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/inbox", nil)
	req.Header.Add("Cache-Control", "max-age=60")
	req.Header.Add("Cache-Control", "must-revalidate")
	got, err := buildSigningString(req, []string{"cache-control"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "cache-control: max-age=60, must-revalidate", got)

	key, pub := newTestKey(t)
	req.Header.Set("Host", "example.com")
	signWith(t, req, key, []string{"(request-target)", "host", "cache-control"}, nil, "")
	require.NoError(t, VerifyRequest(req, pub), "a signature over repeated header values must verify")
}

// hs2019 の (created) / (expires) は、Signature ヘッダーの created / expires
// パラメータから組み立てる (#4438)。引用符の無い整数でも、引用符付きでも読む。
func TestParseSignatureHeader_CreatedExpires(t *testing.T) {
	for in, want := range map[string][4]int64{ // created, hasCreated, expires, hasExpires
		`keyId="k",created=1700000000,expires=1700000300,signature="s"`:         {1700000000, 1, 1700000300, 1},
		`keyId="k", created="1700000000" ,signature="s"`:                        {1700000000, 1, 0, 0},
		`keyId="k",signature="s"`:                                               {0, 0, 0, 0},
		`keyId="k",created=abc,signature="s"`:                                   {0, 0, 0, 0},
		`keyId="k",signature="s,created=99",created=5`:                          {5, 1, 0, 0}, // 引用符の中の , と = は区切りにしない
		`hs2019 keyId="k",created=1,expires=2,signature="s"`:                    {1, 1, 2, 1},
		`keyId="k",xcreated=7,signature="s"`:                                    {0, 0, 0, 0},
		`keyId="k",signature="s",expires=1700000300,created=1700000000,other=1`: {1700000000, 1, 1700000300, 1},
	} {
		got, err := ParseSignatureHeader(in)
		require.NoError(t, err, in)
		b := func(v bool) int64 {
			if v {
				return 1
			}
			return 0
		}
		assert.Equal(t, want, [4]int64{got.Created, b(got.HasCreated), got.Expires, b(got.HasExpires)}, in)
	}
}

// (created) / (expires) を署名に含む要求を確かめられる。パラメータが無ければ組み立て
// られない。
func TestVerifyRequest_CreatedExpires(t *testing.T) {
	key, pub := newTestKey(t)
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/inbox", nil)
	req.Header.Set("Host", "example.com")
	parsed := &ParsedSignature{Created: 1700000000, HasCreated: true, Expires: 1700000300, HasExpires: true}
	headers := []string{"(request-target)", "host", "(created)", "(expires)"}
	got, err := buildSigningString(req, headers, parsed)
	require.NoError(t, err)
	assert.Contains(t, got, "\n(created): 1700000000\n(expires): 1700000300")

	signWith(t, req, key, headers, parsed, "created=1700000000,expires=1700000300,")
	require.NoError(t, VerifyRequest(req, pub))

	// パラメータを書き換えると署名が合わない。
	req.Header.Set("Signature", strings.Replace(req.Header.Get("Signature"), "created=1700000000", "created=1700000001", 1))
	assert.Error(t, VerifyRequest(req, pub))

	_, err = buildSigningString(req, []string{"(created)"}, &ParsedSignature{})
	assert.Error(t, err)
	_, err = buildSigningString(req, []string{"(expires)"}, nil)
	assert.Error(t, err)
}

// 受付は、署名に (created) があればその時刻のずれを、(expires) があれば期限を見る
// (#4438)。署名に入っていなければ見ない (相手が書き換えられる値なので)。
func TestVerifyInboxAdmission_CreatedExpires(t *testing.T) {
	base := time.Unix(1_900_000_000, 0)
	restore := nowFuncForAdmission
	nowFuncForAdmission = func() time.Time { return base }
	t.Cleanup(func() { nowFuncForAdmission = restore })

	body := []byte(`{}`)
	digest := SHA256Digest(body)
	date := base.UTC().Format(http.TimeFormat)
	now := base.Unix()
	signed := []string{"(request-target)", "date", "host", "digest"}
	with := func(extra ...string) []string { return append(append([]string{}, signed...), extra...) }
	for _, tc := range []struct {
		name   string
		parsed ParsedSignature
		want   error
	}{
		{"created within skew", ParsedSignature{Headers: with("(created)"), Created: now - 299, HasCreated: true}, nil},
		{"created too old", ParsedSignature{Headers: with("(created)"), Created: now - 301, HasCreated: true}, ErrInboxCreatedSkew},
		// 約 292 年より先 (time.Time の Sub が飽和する) でも断る。
		{"created far in the future", ParsedSignature{Headers: with("(created)"), Created: 20_000_000_000, HasCreated: true}, ErrInboxCreatedSkew},
		{"created at the int64 limit", ParsedSignature{Headers: with("(created)"), Created: 1<<63 - 1, HasCreated: true}, ErrInboxCreatedSkew},
		{"created at the int64 minimum", ParsedSignature{Headers: with("(created)"), Created: -1 << 63, HasCreated: true}, ErrInboxCreatedSkew},
		{"created in the future", ParsedSignature{Headers: with("(created)"), Created: now + 301, HasCreated: true}, ErrInboxCreatedSkew},
		{"created signed without the parameter", ParsedSignature{Headers: with("(created)")}, ErrInboxSignatureTimeMissing},
		{"created not signed is not checked", ParsedSignature{Headers: with(), Created: now - 9999, HasCreated: true}, nil},
		{"expires in the future", ParsedSignature{Headers: with("(expires)"), Expires: now + 1, HasExpires: true}, nil},
		{"expires right now", ParsedSignature{Headers: with("(expires)"), Expires: now, HasExpires: true}, nil},
		{"expired", ParsedSignature{Headers: with("(expires)"), Expires: now - 1, HasExpires: true}, ErrInboxSignatureExpired},
		{"expires signed without the parameter", ParsedSignature{Headers: with("(expires)")}, ErrInboxSignatureTimeMissing},
		{"expires not signed is not checked", ParsedSignature{Headers: with(), Expires: now - 9999, HasExpires: true}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.parsed
			p.KeyID, p.Signature = "k", "s"
			err := VerifyInboxAdmission(&p, "example.com", "example.com", date, digest, body)
			if tc.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

// RFC 9421 の Signature-Input から keyid を読む (#4438)。無ければ空。
func TestHTTPMessageSignatureKeyID(t *testing.T) {
	h := http.Header{}
	assert.Empty(t, HTTPMessageSignatureKeyID(h))
	h.Set("Signature-Input", `sig1=("@method" "@target-uri" "content-digest");created=1700000000;keyid="https://remote.example/users/alice#main-key";alg="rsa-v1_5-sha256"`)
	assert.Equal(t, "https://remote.example/users/alice#main-key", HTTPMessageSignatureKeyID(h))
	h.Set("Signature-Input", `sig1=("@method");created=1`)
	assert.Empty(t, HTTPMessageSignatureKeyID(h))
}

// Date も、約 292 年より先の時刻を断る (以前は time.Time の Sub の飽和で素通りしていた、#4438)。
func TestVerifyDateSkew_FarFuture(t *testing.T) {
	base := time.Unix(1_900_000_000, 0)
	restore := nowFuncForAdmission
	nowFuncForAdmission = func() time.Time { return base }
	t.Cleanup(func() { nowFuncForAdmission = restore })
	assert.ErrorIs(t, verifyDateSkew("Sat, 01 Jan 2400 00:00:00 GMT"), ErrInboxDateSkew)
	assert.ErrorIs(t, verifyDateSkew("Mon, 01 Jan 0001 00:00:00 GMT"), ErrInboxDateSkew)
	assert.NoError(t, verifyDateSkew(base.UTC().Format(http.TimeFormat)))
	assert.NoError(t, verifyDateSkew(base.Add(300*time.Second).UTC().Format(http.TimeFormat)))
	assert.ErrorIs(t, verifyDateSkew(base.Add(301*time.Second).UTC().Format(http.TimeFormat)), ErrInboxDateSkew)
}

// 受付で時刻を見る値も、署名と同じくつないだ値 (#4438)。
func TestInboxDateHeader_JoinsRepeatedValues(t *testing.T) {
	h := http.Header{}
	h.Add("Date", "Tue")
	h.Add("Date", "15 Dec 2026 10:00:00 GMT")
	assert.Equal(t, "Tue, 15 Dec 2026 10:00:00 GMT", InboxDateHeader(h, []string{"date"}))
	h.Add("X-Date", "Wed")
	h.Add("X-Date", "16 Dec 2026 10:00:00 GMT")
	assert.Equal(t, "Wed, 16 Dec 2026 10:00:00 GMT", InboxDateHeader(h, []string{"x-date"}))
	h.Add("Signature", "first")
	h.Add("Signature", "second")
	assert.Equal(t, "first", SignedHeaderValue(h, "Signature"))
}
