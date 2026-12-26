package urlpreview

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitForWaiters returns once n calls had time to join the running fetch.
// singleflight は待っている数を公開しないので、短く待つしかない。間に合わなくても
// キャッシュから返るだけで、確かめる回数 (1 回) は変わらない。
func waitForWaiters() { time.Sleep(50 * time.Millisecond) }

// Concurrent requests for one URL are one GET, and each caller gets a Result
// of its own.
func TestFetcher_ConcurrentFetchesShareOneRequest(t *testing.T) {
	srv := newCountingServer(t, true)
	f := newDropTestFetcher()

	const n = 20
	results := make([]*Result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			r, err := f.Fetch(context.Background(), srv.URL)
			assert.NoError(t, err)
			if r != nil {
				// /url の handler は返した値の thumbnail と icon を書き換える。
				r.Sitename = new(fmt.Sprint(i))
			}
			results[i] = r
		})
	}
	waitEntered(t, srv.entered)
	waitForWaiters()
	close(srv.release)
	wg.Wait()

	assert.Equal(t, int64(1), srv.hits.Load())
	for i, r := range results {
		require.NotNil(t, r)
		assert.Equal(t, "T1", *r.Title)
		assert.Equal(t, fmt.Sprint(i), *r.Sitename, "callers share one Result")
	}
}

// A caller that goes away neither waits for the fetch nor stops it for the
// others.
func TestFetcher_CancelledCallerDoesNotStopSharedFetch(t *testing.T) {
	srv := newCountingServer(t, true)
	f := newDropTestFetcher()

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := f.Fetch(ctx, srv.URL)
		first <- err
	}()
	waitEntered(t, srv.entered)
	second := make(chan string, 1)
	go func() { second <- fetchTitle(t, f, srv.URL) }()
	waitForWaiters()

	cancel()
	select {
	case err := <-first:
		assert.ErrorIs(t, err, ErrFetchFailed)
	case <-time.After(2 * time.Second):
		t.Fatal("the cancelled caller still waits")
	}
	close(srv.release)
	assert.Equal(t, "T1", <-second)
	assert.Equal(t, int64(1), srv.hits.Load())
}

// A failure is remembered without the text the other side chose, and is gone
// after DropLocal.
func TestFetcher_RemembersFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve http.HandlerFunc
		want  error
	}{
		{"status", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, ErrFetchFailed},
		{"too large", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "2000000")
		}, ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				tc.serve(w, r)
			}))
			t.Cleanup(srv.Close)
			f := newDropTestFetcher()

			for range 3 {
				_, err := f.Fetch(context.Background(), srv.URL)
				require.ErrorIs(t, err, tc.want)
			}
			assert.Equal(t, int64(1), hits.Load(), "a failed URL was fetched again")
			assert.Same(t, tc.want, f.cache.failure(hashURL(srv.URL)), "only the package's error value is kept")

			f.DropLocal()
			_, err := f.Fetch(context.Background(), srv.URL)
			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, int64(2), hits.Load(), "the failure was not dropped")
		})
	}
}

// The remembered failures are bounded in number, and a failure from before a
// drop is not stored.
func TestPreviewCache_FailuresAreBounded(t *testing.T) {
	c := newDropTestFetcher().cache
	for i := range cacheSize + 10 {
		c.addFailure(fmt.Sprint(i), ErrFetchFailed, 0)
	}
	assert.Equal(t, cacheSize, c.failed.Len())

	c.addFailure("old generation", ErrFetchFailed, c.gen+1)
	assert.NoError(t, c.failure("old generation"))
}

// The remembered failure expires much earlier than a preview.
func TestFailureTTLIsShort(t *testing.T) {
	assert.LessOrEqual(t, failureTTL, 5*time.Minute)
	assert.Positive(t, failureTTL)
}

// A request after DropLocal does not join the fetch that started before it.
func TestFetcher_DropLocalStartsNewFlight(t *testing.T) {
	srv := newCountingServer(t, true)
	f := newDropTestFetcher()

	before := make(chan string, 1)
	go func() { before <- fetchTitle(t, f, srv.URL) }()
	waitEntered(t, srv.entered)
	f.DropLocal()

	after := make(chan string, 1)
	go func() { after <- fetchTitle(t, f, srv.URL) }()
	select {
	case got := <-after:
		assert.Equal(t, "T2", got)
	case <-time.After(2 * time.Second):
		t.Error("the request joined the fetch from before the drop")
	}
	close(srv.release)
	assert.Equal(t, "T1", <-before)
}

// The summary proxy's results are cached too, apart from the direct ones.
func TestFetcher_CachesProxyResult(t *testing.T) {
	var hits atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = fmt.Fprintf(w, `{"title":"via proxy","url":%q}`, r.URL.Query().Get("url"))
	}))
	t.Cleanup(proxy.Close)
	page := newCountingServer(t, false)
	f := newDropTestFetcher()
	cfg := Config{Enabled: true, TimeoutMs: 5000, MaxContentLength: 1 << 20, SummaryProxyURL: proxy.URL}
	f.SetConfigProvider(func() (Config, error) { return cfg, nil })

	for range 3 {
		assert.Equal(t, "via proxy", fetchTitle(t, f, page.URL))
	}
	assert.Equal(t, int64(1), hits.Load())

	cfg.SummaryProxyURL = ""
	assert.Equal(t, "T1", fetchTitle(t, f, page.URL), "the proxy's result was used for a direct fetch")
}

// A panic while fetching fails the request instead of ending the process.
func TestFetcher_PanicBecomesFailure(t *testing.T) {
	f := newDropTestFetcher()
	f.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { panic("boom") }))

	_, err := f.Fetch(context.Background(), "https://remote.example/"+strings.Repeat("a", 10))
	assert.ErrorIs(t, err, ErrFetchFailed)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
