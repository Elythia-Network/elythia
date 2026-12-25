package activitypub

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A headers= list that names a header twice, or more names than any signer
// uses, is refused when the Signature header is parsed: before the key is
// looked up and before the signing string is put together.
func TestParseSignatureHeader_RejectsRepeatedAndTooManyHeaders(t *testing.T) {
	header := func(headers string) string {
		return fmt.Sprintf(`keyId="https://remote.example/users/a#main-key",algorithm="rsa-sha256",headers="%s",signature="AAAA"`, headers)
	}
	many := func(n int) string {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("x-h%d", i)
		}
		return strings.Join(names, " ")
	}
	rejected := map[string]string{
		"same name twice":         "(request-target) host date date",
		"same name in other case": "(request-target) host Date date",
		"pseudo header twice":     "(request-target) (request-target) host date",
		"repeated many times":     "(request-target) host date" + strings.Repeat(" a", 100),
		"more names than the max": many(maxSignedHeaders + 1),
		"last headers= wins":      `date",headers="date date`,
		"created twice":           "(created) (created)",
		"repeated far apart":      many(maxSignedHeaders-1) + " x-h0",
	}
	for name, headers := range rejected {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSignatureHeader(header(headers))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid signature header")
		})
	}
	accepted := map[string]string{
		"usual list":            "(request-target) host date digest content-type",
		"exactly the max":       many(maxSignedHeaders),
		"hs2019 pseudo headers": "(request-target) (created) (expires) host",
		"earlier headers= lost": `date date",headers="date`,
	}
	for name, headers := range accepted {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSignatureHeader(header(headers))
			require.NoError(t, err)
		})
	}
}

// The signing string is not put together once the headers it covers add up
// to more than maxSigningStringBytes.
func TestBuildSigningString_RefusesOversizedInput(t *testing.T) {
	newReq := func(values map[string]int) *http.Request {
		req, err := http.NewRequest(http.MethodGet, "https://local.example/notes/1", nil)
		require.NoError(t, err)
		for name, size := range values {
			req.Header.Set(name, strings.Repeat("v", size))
		}
		return req
	}

	// 1 つの値だけで上限を超える。
	_, err := buildSigningString(newReq(map[string]int{"A": maxSigningStringBytes}), []string{"a"}, nil)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)

	// 同じ名前の行をつなぐと超える。
	multi := newReq(nil)
	for range 3 {
		multi.Header.Add("A", strings.Repeat("v", maxSigningStringBytes/2))
	}
	_, err = buildSigningString(multi, []string{"a"}, nil)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)

	// 1 つずつは収まるが、合わせると超える。
	half := maxSigningStringBytes/2 - 8
	_, err = buildSigningString(newReq(map[string]int{"A": half, "B": half, "C": 64}), []string{"a", "b", "c"}, nil)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)

	// 上限ちょうどは作る ("a: " + 値 + "\n" + "b: " + 値)。
	const overhead = len("a: ") + len("\n") + len("b: ")
	fit := maxSigningStringBytes - overhead
	req := newReq(map[string]int{"A": fit / 2, "B": fit - fit/2})
	s, err := buildSigningString(req, []string{"a", "b"}, nil)
	require.NoError(t, err)
	assert.Len(t, s, maxSigningStringBytes)
	req.Header.Set("B", req.Header.Get("B")+"v")
	_, err = buildSigningString(req, []string{"a", "b"}, nil)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)

	// (created) の行でも、合計を見る。
	req = newReq(map[string]int{"A": maxSigningStringBytes - len("a: ") - 4})
	_, err = buildSigningString(req, []string{"a", "(created)"}, &ParsedSignature{Created: 1700000000, HasCreated: true})
	require.ErrorIs(t, err, ErrSigningStringTooLarge)

	// 最後の要素が疑似ヘッダーでも、合計を見る。
	req = newReq(map[string]int{"A": maxSigningStringBytes - len("a: ") - 4})
	_, err = buildSigningString(req, []string{"a", "(request-target)"}, nil)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)
	_, err = buildSigningString(req, []string{"(request-target)", "a"}, nil)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)
}

// A request whose Signature header repeats a name is rejected by the
// verification whatever the headers hold, and a signature made the usual way
// still verifies.
func TestVerifyRequest_RepeatedHeaderNameIsRejected(t *testing.T) {
	key, pub := newTestKey(t)
	body := []byte(`{"type":"Create"}`)
	req, err := http.NewRequest(http.MethodPost, "https://remote.example/inbox", bytes.NewReader(body))
	require.NoError(t, err)
	require.NoError(t, SignRequest(req, key, SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Header.Set("Host", "remote.example")
	require.NoError(t, VerifyRequest(req, pub))

	sig := req.Header.Get("Signature")
	req.Header.Set("Signature", strings.Replace(sig, `headers="(request-target) date host digest"`, `headers="(request-target) date host digest date"`, 1))
	require.NotEqual(t, sig, req.Header.Get("Signature"))
	err = VerifyRequest(req, pub)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "more than once")
}

// The values of one header name are measured before they are joined: over the
// limit, nothing is put together.
func TestJoinHeaderValues(t *testing.T) {
	got, ok := joinHeaderValues([]string{"a", "bc", "d"}, 8)
	require.True(t, ok)
	assert.Equal(t, "a, bc, d", got, "exactly the limit is joined")

	got, ok = joinHeaderValues([]string{"a", "bc", "d"}, 7)
	assert.False(t, ok)
	assert.Empty(t, got)

	got, ok = joinHeaderValues(nil, 0)
	require.True(t, ok)
	assert.Empty(t, got)

	// 同じ名前の行が多数あっても、上限を超えた分は写さない。
	values := make([]string, 4096)
	for i := range values {
		values[i] = strings.Repeat("v", 1024)
	}
	allocs := testing.AllocsPerRun(10, func() {
		_, ok := joinHeaderValues(values, maxSigningStringBytes)
		require.False(t, ok)
	})
	assert.Zero(t, allocs)
}

// Names that fold to the same header under strings.ToLower (the folding the
// signing string uses) count as one name, and the error does not echo a name.
func TestCheckSignedHeaderList_FoldsLikeTheSigningString(t *testing.T) {
	require.Equal(t, strings.ToLower("\u0130x"), strings.ToLower("ix"), "the two names fold to one")
	err := checkSignedHeaderList([]string{"ix", "\u0130x"})
	require.Error(t, err)

	long := strings.Repeat("a", 4096)
	err = checkSignedHeaderList([]string{long, strings.ToUpper(long)})
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 200, "the error does not carry the name")

	require.NoError(t, checkSignedHeaderList([]string{"(request-target)", "host", "date", "digest"}))
}

// Many lines of one header name are refused without being copied: building
// the signing string allocates far less than the values add up to.
func TestBuildSigningString_ManyLinesOfOneNameAreNotCopied(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://local.example/inbox", nil)
	const lines, each = 4096, 1024
	for range lines {
		req.Header.Add("X-Big", strings.Repeat("v", each))
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := buildSigningString(req, []string{"x-big"}, nil)
	runtime.ReadMemStats(&after)
	require.ErrorIs(t, err, ErrSigningStringTooLarge)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(lines*each/4))
}
