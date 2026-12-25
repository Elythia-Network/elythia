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

// The player URL of an oEmbed response is held to the limit of the other URL
// fields: a longer one is dropped, not cut.
func TestParseOEmbedPlayer_SrcOverTheURLLimitIsDropped(t *testing.T) {
	const prefix = "https://player.example.com/"
	player := func(n int) PlayerResult {
		src := prefix + strings.Repeat("a", n-len(prefix))
		require.Len(t, src, n)
		return parseOEmbedPlayer(oembedResponse{Type: "rich", HTML: `<iframe src="` + src + `"></iframe>`})
	}
	at := player(maxURLBytes)
	require.NotNil(t, at.URL)
	assert.Len(t, *at.URL, maxURLBytes)

	over := player(maxURLBytes + 1)
	assert.Nil(t, over.URL)
	assert.Equal(t, []string{}, over.Allow)
}

// pageWithOEmbed serves a page that points at an oEmbed document.
func pageWithOEmbed(t *testing.T, oembedBody []byte) *httptest.Server {
	t.Helper()
	oembed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(oembedBody)
	}))
	t.Cleanup(oembed.Close)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="t">` +
			`<link rel="alternate" type="application/json+oembed" href="` + oembed.URL + `"></head></html>`))
	}))
	t.Cleanup(page.Close)
	return page
}

// A page whose oEmbed document carries a huge iframe src yields a preview
// without a player, and what the cache keeps for it stays small.
func TestFetcher_HugeOEmbedPlayerURLIsNotServedOrCached(t *testing.T) {
	body, err := json.Marshal(oembedResponse{
		Type: "rich",
		HTML: `<iframe src="https://player.example.com/?` + strings.Repeat("a", 200<<10) + `"></iframe>`,
	})
	require.NoError(t, err)
	// oEmbed の文書の上限には収まる。player を落とすのは src の長さ。
	require.Less(t, len(body), maxOEmbedBytes)
	page := pageWithOEmbed(t, body)
	f := newTestFetcher(Config{Enabled: true, AllowRedirect: true, TimeoutMs: 5000, MaxContentLength: 4 << 20})

	res, err := f.Fetch(context.Background(), page.URL)
	require.NoError(t, err)
	assert.Nil(t, res.Player.URL)
	require.NotNil(t, res.Title)
	assert.Equal(t, "t", *res.Title)

	cached, _, ok := f.cache.get(hashURL(page.URL))
	require.True(t, ok, "the preview itself is cached")
	assert.Less(t, len(cached), 4<<10)
}

// No more than maxOEmbedBytes of an oEmbed document is read, whatever the
// limit of the page is: a longer document does not parse and gives no player.
func TestFetcher_OEmbedDocumentIsReadUpToItsOwnLimit(t *testing.T) {
	doc := func(pad int) []byte {
		body, err := json.Marshal(map[string]any{
			"type":    "rich",
			"html":    `<iframe src="https://player.example.com/v"></iframe>`,
			"padding": strings.Repeat("a", pad),
		})
		require.NoError(t, err)
		return body
	}
	cfg := Config{Enabled: true, AllowRedirect: true, TimeoutMs: 5000, MaxContentLength: 4 << 20}

	small := doc(1024)
	res, err := newTestFetcher(cfg).Fetch(context.Background(), pageWithOEmbed(t, small).URL)
	require.NoError(t, err)
	require.NotNil(t, res.Player.URL, "a document within the limit gives a player")

	large := doc(maxOEmbedBytes)
	require.Greater(t, len(large), maxOEmbedBytes)
	res, err = newTestFetcher(cfg).Fetch(context.Background(), pageWithOEmbed(t, large).URL)
	require.NoError(t, err)
	assert.Nil(t, res.Player.URL)

	// ページの上限のほうが小さければ、そちらに従う。
	cfg.MaxContentLength = 512
	res, err = newTestFetcher(cfg).Fetch(context.Background(), pageWithOEmbed(t, small).URL)
	require.NoError(t, err)
	assert.Nil(t, res.Player.URL)
}

// The cache does not keep an encoded preview larger than
// maxCachedPreviewBytes.
func TestPreviewCache_DoesNotKeepLargeEntries(t *testing.T) {
	f := newTestFetcher(Config{Enabled: true})
	_, gen, _ := f.cache.get("k")

	f.cache.add("at", make([]byte, maxCachedPreviewBytes), gen)
	_, _, ok := f.cache.get("at")
	assert.True(t, ok)

	f.cache.add("over", make([]byte, maxCachedPreviewBytes+1), gen)
	_, _, ok = f.cache.get("over")
	assert.False(t, ok)
}

// The summary proxy's player URL is held to the same limit as the direct
// path's.
func TestFetcher_FetchViaProxy_PlayerURLOverTheLimitIsDropped(t *testing.T) {
	serve := func(playerURL string) *Result {
		body, err := json.Marshal(map[string]any{
			"url":    "https://example.com/page",
			"player": map[string]any{"url": playerURL, "width": 640, "height": 360, "allow": []string{"autoplay"}},
		})
		require.NoError(t, err)
		res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
		require.NoError(t, err)
		return res
	}
	const prefix = "https://player.example.com/"
	at := serve(prefix + strings.Repeat("a", maxURLBytes-len(prefix)))
	require.NotNil(t, at.Player.URL)
	assert.Len(t, *at.Player.URL, maxURLBytes)

	over := serve(prefix + strings.Repeat("a", maxURLBytes-len(prefix)+1))
	assert.Nil(t, over.Player.URL)
	assert.Nil(t, over.Player.Width)
	assert.Equal(t, []string{}, over.Player.Allow)
}

// The summary proxy's allow list is narrowed to the features the direct path
// lets through, without repeats; a missing list becomes an empty one.
func TestFetcher_FetchViaProxy_PlayerAllowIsNarrowed(t *testing.T) {
	serve := func(player map[string]any) *Result {
		body, err := json.Marshal(map[string]any{"url": "https://example.com/page", "player": player})
		require.NoError(t, err)
		res, err := proxyServing(t, body).Fetch(context.Background(), "https://example.com/page")
		require.NoError(t, err)
		return res
	}
	res := serve(map[string]any{
		"url":   "https://player.example.com/v",
		"allow": []string{"autoplay", "camera", "Fullscreen", "autoplay", "microphone *", "fullscreen"},
	})
	require.NotNil(t, res.Player.URL)
	assert.Equal(t, []string{"autoplay", "fullscreen"}, res.Player.Allow)

	res = serve(map[string]any{"url": "https://player.example.com/v"})
	assert.Equal(t, []string{}, res.Player.Allow)
}

// A result too large to cache is still served, and fetched again next time.
func TestFetcher_ResultTooLargeToCacheIsServed(t *testing.T) {
	// JSON は & を 6 バイトで書くので、上限内の欄だけで 64KiB を超えられる。
	amp := strings.Repeat("&", maxURLBytes-len("https://example.com/"))
	hits := 0
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>t</title>` +
			`<meta property="og:image" content="https://example.com/` + amp + `">` +
			`<link rel="icon" href="https://example.com/` + amp + `">` +
			`<link rel="alternate" type="application/activity+json" href="https://example.com/` + amp + `">` +
			`</head></html>`))
	}))
	t.Cleanup(page.Close)
	target := page.URL + "/?" + strings.Repeat("&", 6<<10)
	f := newTestFetcher(Config{Enabled: true, AllowRedirect: true, TimeoutMs: 5000, MaxContentLength: 4 << 20})

	for range 2 {
		res, err := f.Fetch(context.Background(), target)
		require.NoError(t, err)
		require.NotNil(t, res.Thumbnail)
		data, err := json.Marshal(res)
		require.NoError(t, err)
		require.Greater(t, len(data), maxCachedPreviewBytes, "premise: the result is over the cache's entry limit")
	}
	_, _, ok := f.cache.get(hashURL(target))
	assert.False(t, ok)
	assert.Equal(t, 2, hits)
}
