package safehttp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPurposeOf(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, PurposeOther, PurposeOf(ctx), "no purpose")
	for _, p := range Purposes {
		assert.Equal(t, p, PurposeOf(WithPurpose(ctx, p)))
	}
	assert.Equal(t, PurposeOther, PurposeOf(WithPurpose(ctx, Purpose("upload"))), "a purpose outside the set")
}

// 用途の印は、ctx に無ければ付け、あれば呼び出し側の印を残す (#4303)。
func TestTagPurpose(t *testing.T) {
	var got Purpose
	var tagged bool
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = PurposeOf(r.Context())
		_, tagged = r.Context().Value(purposeKey{}).(Purpose)
		return &http.Response{StatusCode: http.StatusOK}, nil
	})
	rt := TagPurpose(next, PurposeMedia)

	req, err := http.NewRequest(http.MethodGet, "https://remote.example/", nil)
	require.NoError(t, err)
	_, err = rt.RoundTrip(req)
	require.NoError(t, err)
	assert.Equal(t, PurposeMedia, got)
	assert.True(t, tagged, "the purpose is put on the context, for the layers below")
	_, onCaller := req.Context().Value(purposeKey{}).(Purpose)
	assert.False(t, onCaller, "the caller's request is not changed")

	req = req.WithContext(WithPurpose(req.Context(), PurposeDeliver))
	_, err = rt.RoundTrip(req)
	require.NoError(t, err)
	assert.Equal(t, PurposeDeliver, got, "the caller's purpose wins")

	u, ok := rt.(interface{ Unwrap() http.RoundTripper })
	require.True(t, ok)
	assert.NotNil(t, u.Unwrap())
}

// 用途と結果 (応答あり / エラー) ごとに数える (#4303)。
func TestRequestCounter_CountsByPurposeAndResult(t *testing.T) {
	fail := errors.New("dial failed")
	var c RequestCounter
	rt := c.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/fail" {
			return nil, fail
		}
		return &http.Response{StatusCode: http.StatusInternalServerError}, nil
	}))
	send := func(p Purpose, path string) {
		req, err := http.NewRequest(http.MethodGet, "https://remote.example"+path, nil)
		require.NoError(t, err)
		if p != "" {
			req = req.WithContext(WithPurpose(req.Context(), p))
		}
		resp, err := rt.RoundTrip(req)
		if path == "/fail" {
			assert.ErrorIs(t, err, fail, "the error is passed through")
			return
		}
		require.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode, "the response is passed through")
	}
	send(PurposeDeliver, "/")
	send(PurposeDeliver, "/")
	send(PurposeDeliver, "/fail")
	send(PurposeFetch, "/fail")
	send(PurposeMedia, "/")
	send("", "/")
	send(Purpose("upload"), "/fail")

	snap := c.Snapshot()
	assert.EqualValues(t, 2, snap.Get(PurposeDeliver, ResultResponse))
	assert.EqualValues(t, 1, snap.Get(PurposeDeliver, ResultError))
	assert.EqualValues(t, 0, snap.Get(PurposeFetch, ResultResponse))
	assert.EqualValues(t, 1, snap.Get(PurposeFetch, ResultError))
	assert.EqualValues(t, 1, snap.Get(PurposeMedia, ResultResponse))
	assert.EqualValues(t, 0, snap.Get(PurposeMedia, ResultError))
	assert.EqualValues(t, 1, snap.Get(PurposeOther, ResultResponse), "a request without a purpose is other")
	assert.EqualValues(t, 1, snap.Get(PurposeOther, ResultError), "a purpose outside the set is other")

	u, ok := rt.(interface{ Unwrap() http.RoundTripper })
	require.True(t, ok)
	assert.NotNil(t, u.Unwrap())
}

func TestRequestCounts_Sub(t *testing.T) {
	var c RequestCounter
	rt := TagPurpose(c.Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK}, nil
	})), PurposeFetch)
	get := func() {
		req, err := http.NewRequest(http.MethodGet, "https://remote.example/", nil)
		require.NoError(t, err)
		_, err = rt.RoundTrip(req)
		require.NoError(t, err)
	}
	get()
	before := c.Snapshot()
	get()
	get()
	d := c.Snapshot().Sub(before)
	assert.EqualValues(t, 2, d.Get(PurposeFetch, ResultResponse))
	assert.EqualValues(t, 0, d.Get(PurposeFetch, ResultError))
	assert.EqualValues(t, 0, d.Get(PurposeOther, ResultResponse))
}

func TestProxyFailover_Unwrap(t *testing.T) {
	next := &http.Transport{}
	u, ok := ProxyFailover(next).(interface{ Unwrap() http.RoundTripper })
	require.True(t, ok)
	assert.Same(t, next, u.Unwrap())
}
