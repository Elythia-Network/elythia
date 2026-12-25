package federation

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowStatsServer answers /api/users/show only after release is closed and
// records the paths it was asked for.
type slowStatsServer struct {
	mu      sync.Mutex
	paths   []string
	release chan struct{}
}

func (s *slowStatsServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func newSlowStatsServer(t *testing.T, release bool) (*RemoteStatsFetcher, *slowStatsServer) {
	t.Helper()
	s := &slowStatsServer{release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-s.release:
			_, _ = w.Write([]byte(`{"notesCount":7,"followersCount":8,"followingCount":9}`))
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	if !release {
		t.Cleanup(func() { close(s.release) })
	}
	return newRemoteStatsFetcherWithTransport(redirectTransport{target: srv.URL}), s
}

// The caller stops waiting when its own deadline passes, and the value the
// host returns later is there for the next call.
func TestRemoteStatsFetcher_Fetch_KeepsFetchingAfterCallerLeaves(t *testing.T) {
	f, srv := newSlowStatsServer(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	assert.Nil(t, f.Fetch(ctx, "slow.example", "alice"))
	assert.Less(t, time.Since(start), 3*time.Second, "waited past the caller's deadline")

	close(srv.release)
	require.Eventually(t, func() bool { return f.cache.Contains("slow.example|alice") }, 5*time.Second, 5*time.Millisecond)
	stats := f.Fetch(context.Background(), "slow.example", "alice")
	require.NotNil(t, stats, "取り消しを失敗として覚えている")
	assert.Equal(t, 7, stats.NotesCount)
	assert.Equal(t, []string{"/api/users/show"}, srv.seen())
}

// A host that does not answer is asked once: neither the Mastodon-compat
// endpoint nor its other users are tried until the mark expires.
func TestRemoteStatsFetcher_Fetch_UnreachableHostIsSkipped(t *testing.T) {
	f, srv := newSlowStatsServer(t, false)
	f.client.Timeout = time.Second

	assert.Nil(t, f.Fetch(context.Background(), "dead.example", "alice"))
	assert.Equal(t, []string{"/api/users/show"}, srv.seen(), "応答しないホストに2本目を出している")
	assert.Nil(t, f.Fetch(context.Background(), "dead.example", "bob"))
	assert.Nil(t, f.FetchAccountCreatedAt(context.Background(), "dead.example", "carol"))
	assert.Len(t, srv.seen(), 1, "応答しなかったホストへ続けて出している")

	// 印のあるホストは、取得の空きを待たずに諦める。
	slots := f.fetchSlots
	f.fetchSlots = make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assert.Nil(t, f.Fetch(ctx, "dead.example", "dave"))
	assert.NoError(t, ctx.Err(), "空きを待った")
	f.fetchSlots = slots

	f.createdHostDown.Add("dead.example", time.Now().Add(-remoteCreatedAtHostDownTTL-time.Second))
	assert.Nil(t, f.Fetch(context.Background(), "dead.example", "bob"))
	assert.Len(t, srv.seen(), 2)
}

// A canceled FetchAccountCreatedAt says nothing about the host.
func TestRemoteStatsFetcher_FetchAccountCreatedAt_CancelDoesNotMarkHost(t *testing.T) {
	f, srv := newSlowStatsServer(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.Nil(t, f.FetchAccountCreatedAt(ctx, "slow.example", "alice"))
	}()
	require.Eventually(t, func() bool { return len(srv.seen()) == 1 }, 5*time.Second, 5*time.Millisecond)
	cancel()
	<-done
	assert.False(t, f.createdHostDown.Contains("slow.example"))
}

// Fetches go on after their callers leave, so their number is capped.
func TestRemoteStatsFetcher_Fetch_CapsRunningFetches(t *testing.T) {
	f, srv := newSlowStatsServer(t, true)
	f.fetchSlots = make(chan struct{}, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for _, name := range []string{"a", "b", "c", "d"} {
		wg.Go(func() { f.Fetch(ctx, name+".example", "alice") })
	}
	wg.Wait()
	require.Eventually(t, func() bool { return len(srv.seen()) >= 2 }, 5*time.Second, 5*time.Millisecond, "枠いっぱいまで走らない")
	assert.Never(t, func() bool { return len(srv.seen()) > 2 }, 100*time.Millisecond, 10*time.Millisecond)
	close(srv.release)
	require.Eventually(t, func() bool { return f.cache.Len() == 4 }, 5*time.Second, 5*time.Millisecond, "空きを待った取得が走らない")
}

// A host that answers slowly holds only its own share of the slots, and the
// fetches waiting for that share hold none.
func TestRemoteStatsFetcher_Fetch_CapsRunningFetchesPerHost(t *testing.T) {
	f, srv := newSlowStatsServer(t, true)
	f.fetchSlots = make(chan struct{}, maxRemoteStatsFetchesPerHost+1)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for i := range maxRemoteStatsFetchesPerHost + 3 {
		wg.Go(func() { f.Fetch(ctx, "slow.example", "user"+strconv.Itoa(i)) })
	}
	wg.Wait()
	require.Eventually(t, func() bool { return len(srv.seen()) >= maxRemoteStatsFetchesPerHost }, 5*time.Second, 5*time.Millisecond)
	assert.Never(t, func() bool { return len(srv.seen()) > maxRemoteStatsFetchesPerHost }, 100*time.Millisecond, 10*time.Millisecond)

	other, cancelOther := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelOther()
	f.Fetch(other, "other.example", "alice")
	require.Eventually(t, func() bool { return len(srv.seen()) == maxRemoteStatsFetchesPerHost+1 }, 5*time.Second, 5*time.Millisecond, "別のホストの取得が始まらない")

	close(srv.release)
	require.Eventually(t, func() bool { return f.cache.Len() == maxRemoteStatsFetchesPerHost+4 }, 5*time.Second, 5*time.Millisecond, "空きを待った取得が走らない")
}

// Waiting for a slot does not eat into the deadline of the fetch: otherwise a
// host that answers would be marked as down.
func TestRemoteStatsFetcher_Fetch_WaitIsNotPartOfTheDeadline(t *testing.T) {
	rt := &deadlineTransport{}
	f := newRemoteStatsFetcherWithTransport(rt)
	f.client.Timeout = 0
	f.fetchSlots = make(chan struct{}, 1)
	f.fetchSlots <- struct{}{}
	const wait = 300 * time.Millisecond
	time.AfterFunc(wait, func() { <-f.fetchSlots })
	start := time.Now()
	f.Fetch(context.Background(), "h.example", "alice")
	require.False(t, rt.deadline.IsZero())
	assert.GreaterOrEqual(t, rt.deadline.Sub(start), remoteStatsFetchTimeout+wait-50*time.Millisecond)
}

// deadlineTransport records the deadline of the first request and fails it.
type deadlineTransport struct{ deadline time.Time }

func (d *deadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.deadline.IsZero() {
		d.deadline, _ = r.Context().Deadline()
	}
	return nil, io.ErrUnexpectedEOF
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) { panic("boom") }

// The fetch runs outside the request goroutine, where a panic would take the
// whole process down.
func TestRemoteStatsFetcher_Fetch_RecoversPanic(t *testing.T) {
	f := newRemoteStatsFetcherWithTransport(panicTransport{})
	f.client.Timeout = 0
	assert.Nil(t, f.Fetch(context.Background(), "h.example", "alice"))
}
