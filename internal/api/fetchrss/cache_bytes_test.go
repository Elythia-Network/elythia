package fetchrss

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cacheSum returns the number of entries and the size of the bodies the cache
// holds, counted from the map, next to the running total.
func cacheSum(h *Handler) (entries, sum, total int) {
	h.cacheMu.Lock()
	defer h.cacheMu.Unlock()
	for k, e := range h.cache {
		sum += len(k) + len(e.body)
	}
	return len(h.cache), sum, h.cacheBytes
}

func requireCacheConsistent(t *testing.T, h *Handler) (entries, total int) {
	t.Helper()
	entries, sum, total := cacheSum(h)
	require.Equal(t, sum, total, "the running total must match the bodies held")
	return entries, total
}

// A feed whose packed response is larger than MaxCachedBodyBytes is served
// but not kept: the size of what the cache holds does not depend on how many
// such URLs are asked for.
func TestFetchRSS_LargeResponseIsServedButNotCached(t *testing.T) {
	var hits atomic.Int32
	// 本文は入力の上限に収まるが、整形後の JSON はエスケープで数倍になる。
	big := `<?xml version="1.0"?><rss version="2.0"><channel><title>t</title><item><title>i</title>` +
		`<description><![CDATA[` + strings.Repeat("&", 400<<10) + `]]></description></item></channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, big)
	}))
	t.Cleanup(srv.Close)
	h := newTestHandler(t, srv)

	for i := range 5 {
		target := fmt.Sprintf("%s/?n=%d", srv.URL, i%2)
		c, rec := newRequestCtx(http.MethodGet, "/api/fetch-rss?url="+url.QueryEscape(target))
		require.NoError(t, h.Fetch(c))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Greater(t, rec.Body.Len(), MaxCachedBodyBytes, "the fixture must be over the limit")
	}
	assert.EqualValues(t, 5, hits.Load(), "nothing is served from the cache")
	entries, total := requireCacheConsistent(t, h)
	assert.Zero(t, entries)
	assert.Zero(t, total)
}

// The bodies held stay within the byte limit: the entries that expire first
// are evicted to make room.
func TestCachePut_EvictsToStayWithinByteLimit(t *testing.T) {
	h := New(&http.Client{}, testUserAgent)
	now := time.Now()
	h.SetClock(func() time.Time { return now })
	// キーは 1 バイトなので、1 件は 1000 バイト。
	body := make([]byte, 999)
	h.SetCacheMaxBytes(2500)

	for i, key := range []string{"a", "b", "c", "d"} {
		now = now.Add(time.Second)
		h.cachePut(key, body, 0)
		entries, total := requireCacheConsistent(t, h)
		assert.LessOrEqual(t, total, 2500)
		assert.Equal(t, min(i+1, 2), entries)
	}
	_, _, okA := h.cacheGet("a")
	_, _, okB := h.cacheGet("b")
	_, _, okC := h.cacheGet("c")
	_, _, okD := h.cacheGet("d")
	assert.False(t, okA)
	assert.False(t, okB)
	assert.True(t, okC, "the entries that expire first are the ones evicted")
	assert.True(t, okD)

	// 1 件で全体の上限を超えるものは積まない。積んであるものは残す。
	h.cachePut("huge", make([]byte, 2501-len("huge")), 0)
	entries, total := requireCacheConsistent(t, h)
	assert.Equal(t, 2, entries)
	assert.Equal(t, 2000, total)
	_, _, ok := h.cacheGet("huge")
	assert.False(t, ok)
}

// An entry over MaxCachedBodyBytes is not stored, and the value held under the
// same key is dropped so a stale response is not served in its place.
func TestCachePut_BodyOverTheEntryLimit(t *testing.T) {
	h := New(&http.Client{}, testUserAgent)
	h.cachePut("k", make([]byte, MaxCachedBodyBytes-1), 0)
	entries, total := requireCacheConsistent(t, h)
	require.Equal(t, 1, entries, "an entry of exactly the limit is kept")
	require.Equal(t, MaxCachedBodyBytes, total)

	h.cachePut("k", make([]byte, MaxCachedBodyBytes), 0)
	entries, total = requireCacheConsistent(t, h)
	assert.Zero(t, entries)
	assert.Zero(t, total)
}

// Storing an entry sweeps the expired ones, so URLs that are never asked for
// again do not stay until other URLs push them out.
func TestCachePut_SweepsExpiredEntries(t *testing.T) {
	h := New(&http.Client{}, testUserAgent)
	now := time.Now()
	h.SetClock(func() time.Time { return now })
	for i := range 10 {
		h.cachePut(fmt.Sprintf("old%d", i), make([]byte, 100), 0)
	}
	entries, total := requireCacheConsistent(t, h)
	require.Equal(t, 10, entries)
	require.Equal(t, 10*(len("old0")+100), total)

	now = now.Add(h.cacheTTL + time.Second)
	h.cachePut("new", make([]byte, 7), 0)
	entries, total = requireCacheConsistent(t, h)
	assert.Equal(t, 1, entries)
	assert.Equal(t, len("new")+7, total)
}

// The running total follows every way an entry leaves or is replaced.
func TestCache_TotalFollowsReplaceExpireAndDrop(t *testing.T) {
	h := New(&http.Client{}, testUserAgent)
	now := time.Now()
	h.SetClock(func() time.Time { return now })

	h.cachePut("k", make([]byte, 100), 0)
	h.cachePut("k", make([]byte, 30), 0)
	entries, total := requireCacheConsistent(t, h)
	assert.Equal(t, 1, entries)
	assert.Equal(t, len("k")+30, total, "replacing a key does not count it twice")

	now = now.Add(h.cacheTTL + time.Second)
	_, _, ok := h.cacheGet("k")
	assert.False(t, ok)
	entries, total = requireCacheConsistent(t, h)
	assert.Zero(t, entries)
	assert.Zero(t, total, "an entry dropped on read leaves the total")

	h.cachePut("k", make([]byte, 50), 0)
	h.DropLocal()
	entries, total = requireCacheConsistent(t, h)
	assert.Zero(t, entries)
	assert.Zero(t, total, "DropLocal resets the total")

	// 件数の上限で追い出したときも合計が合う。
	h.SetCacheMaxEntries(2)
	for i := range 5 {
		now = now.Add(time.Second)
		h.cachePut(fmt.Sprintf("n%d", i), make([]byte, 10), h.cacheGen)
	}
	entries, total = requireCacheConsistent(t, h)
	assert.Equal(t, 2, entries)
	assert.Equal(t, 2*(len("n0")+10), total)
}

func TestSetCacheMaxBytes_RejectsNonPositive(t *testing.T) {
	h := New(&http.Client{}, testUserAgent)
	require.Equal(t, DefaultCacheMaxBytes, h.cacheMaxBytes)
	h.SetCacheMaxBytes(0)
	h.SetCacheMaxBytes(-1)
	assert.Equal(t, DefaultCacheMaxBytes, h.cacheMaxBytes)
	h.SetCacheMaxBytes(10)
	assert.Equal(t, 10, h.cacheMaxBytes)
}

// The key counts against the limits like the body: long URLs cannot be piled
// up outside the byte limit.
func TestCachePut_KeyCountsAgainstTheLimits(t *testing.T) {
	h := New(&http.Client{}, testUserAgent)
	now := time.Now()
	h.SetClock(func() time.Time { return now })
	h.SetCacheMaxBytes(1000)
	for i := range 20 {
		now = now.Add(time.Second)
		h.cachePut(fmt.Sprintf("%0300d", i), []byte("x"), 0)
		_, total := requireCacheConsistent(t, h)
		require.LessOrEqual(t, total, 1000)
	}
	entries, total := requireCacheConsistent(t, h)
	assert.Equal(t, 3, entries)
	assert.Equal(t, 3*301, total)

	// キーだけで 1 件の上限を超えるものは積まない。
	h.SetCacheMaxBytes(DefaultCacheMaxBytes)
	h.cachePut(strings.Repeat("k", MaxCachedBodyBytes), []byte("x"), 0)
	entries, _ = requireCacheConsistent(t, h)
	assert.Equal(t, 3, entries)
}
