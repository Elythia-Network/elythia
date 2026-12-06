package urlpreview

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func proxyServing(t *testing.T, body []byte) *Fetcher {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return newTestFetcher(Config{Enabled: true, SummaryProxyURL: srv.URL})
}

// proxyBodyOfSize returns a valid proxy response padded to exactly n bytes.
func proxyBodyOfSize(t *testing.T, n int) []byte {
	t.Helper()
	const head, tail = `{"url":"https://example.com/page","description":"`, `"}`
	pad := n - len(head) - len(tail)
	require.Positive(t, pad)
	body := []byte(head + strings.Repeat("a", pad) + tail)
	require.Len(t, body, n)
	return body
}

func TestFetcher_FetchViaProxy_ResponseSizeLimit(t *testing.T) {
	t.Run("at the limit", func(t *testing.T) {
		f := proxyServing(t, proxyBodyOfSize(t, maxProxyResponseBytes))
		res, err := f.Fetch(context.Background(), "https://example.com/page")
		require.NoError(t, err)
		assert.Equal(t, "https://example.com/page", res.URL)
	})
	t.Run("over the limit", func(t *testing.T) {
		f := proxyServing(t, proxyBodyOfSize(t, maxProxyResponseBytes+1))
		_, err := f.Fetch(context.Background(), "https://example.com/page")
		assert.ErrorIs(t, err, ErrFetchFailed)
	})
	// 上限で切った先頭だけでも正しい JSON になる形。切って読むのではなく、
	// 超えたこと自体で失敗にする。
	t.Run("over the limit by trailing whitespace", func(t *testing.T) {
		body := append(proxyBodyOfSize(t, maxProxyResponseBytes), ' ')
		_, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
		assert.ErrorIs(t, err, ErrFetchFailed)
	})
}

func TestFetcher_FetchViaProxy_ClipsLikeTheDirectPath(t *testing.T) {
	longURL := "https://example.com/" + strings.Repeat("p", maxURLBytes)
	okURL := "https://example.com/ok"
	body, err := json.Marshal(map[string]any{
		"url":         "https://example.com/page",
		"title":       strings.Repeat("t", maxTitleRunes+1),
		"description": strings.Repeat("d", maxDescriptionRunes+1),
		"sitename":    strings.Repeat("s", maxSitenameRunes+1),
		"thumbnail":   longURL,
		"icon":        okURL,
		"activityPub": longURL,
		"player":      map[string]any{"url": okURL, "allow": []string{}},
	})
	require.NoError(t, err)

	res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
	require.NoError(t, err)
	require.NotNil(t, res.Title)
	assert.Equal(t, strings.Repeat("t", maxTitleRunes)+"...", *res.Title)
	require.NotNil(t, res.Description)
	assert.Equal(t, strings.Repeat("d", maxDescriptionRunes)+"...", *res.Description)
	require.NotNil(t, res.Sitename)
	assert.Equal(t, strings.Repeat("s", maxSitenameRunes)+"...", *res.Sitename)
	assert.Nil(t, res.Thumbnail)
	require.NotNil(t, res.Icon)
	assert.Equal(t, okURL, *res.Icon)
	assert.Nil(t, res.ActivityPub)
	require.NotNil(t, res.Player.URL)
	assert.Equal(t, okURL, *res.Player.URL)
}

// 長すぎる url は、直接取得で og:url を捨てるときと同じく要求した URL に戻す。
func TestFetcher_FetchViaProxy_TooLongURLFallsBackToTheRequestedURL(t *testing.T) {
	body, err := json.Marshal(map[string]any{"url": "https://example.com/" + strings.Repeat("p", maxURLBytes)})
	require.NoError(t, err)
	res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/page", res.URL)
}

// proxy が url を返さなければ、これまでどおり失敗にする。
func TestFetcher_FetchViaProxy_MissingURLFails(t *testing.T) {
	_, err := proxyServing(t, []byte(`{"title":"x"}`)).Fetch(context.Background(), "https://example.com/page")
	assert.ErrorIs(t, err, ErrFetchFailed)
}

func TestFetcher_ActivityPubMustBeHTTP(t *testing.T) {
	cases := []struct {
		name string
		ap   string
		want *string
	}{
		{name: "https", ap: "https://example.com/users/alice", want: new("https://example.com/users/alice")},
		{name: "javascript", ap: "javascript:alert(1)"},
		{name: "no host", ap: "https:///users/alice"},
	}
	t.Run("proxy/relative", func(t *testing.T) {
		body, err := json.Marshal(map[string]any{"url": "https://example.com/page", "activityPub": "/users/alice"})
		require.NoError(t, err)
		res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
		require.NoError(t, err)
		assert.Equal(t, new("https://example.com/users/alice"), res.ActivityPub)
	})
	// 長すぎる url を要求した URL に戻してから、それを基準に解決する。
	t.Run("proxy/relative with a too long url", func(t *testing.T) {
		// 長い url のディレクトリを基準にすると、解決した値も上限を超えて落ちる。
		body, err := json.Marshal(map[string]any{"url": "https://example.com/" + strings.Repeat("p", maxURLBytes) + "/", "activityPub": "alice"})
		require.NoError(t, err)
		res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/users/page")
		require.NoError(t, err)
		assert.Equal(t, new("https://example.com/users/alice"), res.ActivityPub)
	})
	for _, tc := range cases {
		t.Run("proxy/"+tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"url": "https://example.com/page", "activityPub": tc.ap})
			require.NoError(t, err)
			res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.ActivityPub)
		})
		t.Run("direct/"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<html><head><link rel="alternate" type="application/activity+json" href="` + tc.ap + `"></head></html>`))
			}))
			t.Cleanup(srv.Close)
			f := newTestFetcher(Config{Enabled: true, TimeoutMs: 5000, MaxContentLength: 1 << 20})
			res, err := f.Fetch(context.Background(), srv.URL)
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.ActivityPub)
		})
		// 検証する前の版が積んだ値がキャッシュに残っていても、読むときに捨てる。
		t.Run("cache/"+tc.name, func(t *testing.T) {
			const page = "https://example.com/cached"
			f := newTestFetcher(Config{Enabled: true})
			key := hashURL(page)
			_, gen, _ := f.cache.get(key)
			data, err := json.Marshal(map[string]any{"url": page, "activityPub": tc.ap})
			require.NoError(t, err)
			f.cache.add(key, data, gen)
			res, err := f.Fetch(context.Background(), page)
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.ActivityPub)
		})
	}
}
