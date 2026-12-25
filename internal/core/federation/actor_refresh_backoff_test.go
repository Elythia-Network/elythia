package federation

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// newExpiredActorsResolver returns a resolver that knows alice and bob of
// down.example and carol of other.example, all past their TTL and with stored
// keys, a fetcher that fails with err, and the resolver's clock.
func newExpiredActorsResolver(t *testing.T, err error) (*Resolver, *slowActorFetcher, *time.Time) {
	t.Helper()
	_, pub, kerr := activitypub.GenerateRSAKeypair()
	require.NoError(t, kerr)
	f := &slowActorFetcher{pem: pub, err: err}
	users := testutil.NewMockUserRepository()
	keys := memPublickeyStore{}
	r := NewResolverNilDeps(users, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"), f, nil)
	now := time.Now()
	r.SetClock(func() time.Time { return now })
	old := now.Add(-2 * DefaultActorTTL)
	for name, host := range map[string]string{"alice": "down.example", "bob": "down.example", "carol": "other.example"} {
		uri := expiredActorURI(name, host)
		require.NoError(t, users.Create(&model.User{ID: name, Username: name, Host: &host, URI: &uri, LastFetchedAt: &old}))
		require.NoError(t, keys.Upsert(&model.UserPublickey{UserID: name, KeyID: uri + "#main-key", KeyPEM: pub}))
	}
	r.SetPublickeyRepo(keys)
	return r, f, &now
}

func expiredActorURI(name, host string) string { return fmt.Sprintf("https://%s/users/%s", host, name) }

// An expired actor whose refresh failed is served from the stored row, and is
// fetched again only after the backoff.
func TestResolveActor_FailedRefreshBacksOff(t *testing.T) {
	r, f, now := newExpiredActorsResolver(t, errors.New("unexpected status: 503"))
	alice, bob := expiredActorURI("alice", "down.example"), expiredActorURI("bob", "down.example")
	resolve := func(uri string) {
		t.Helper()
		// 受信 1 件で、署名の検証とハンドラが続けて同じ actor を解決する。
		for _, fn := range []func(string) (*model.User, error){r.ResolveSigner, r.ResolveActor, r.ResolveActor} {
			u, err := fn(uri)
			require.NoError(t, err)
			require.Equal(t, uri, *u.URI)
		}
	}
	resolve(alice)
	assert.Equal(t, []string{alice}, f.started)
	// 応答はあったので、同じホストの別の actor は止めない。
	resolve(bob)
	assert.Equal(t, []string{alice, bob}, f.started)

	// 利用者の操作や Move での取り直しは待たない。
	_, err := r.RefreshActor(alice)
	require.Error(t, err)
	assert.Equal(t, 3, f.count())

	*now = now.Add(actorRefreshRetryAfter)
	f.err = nil
	resolve(alice)
	assert.Equal(t, 4, f.count(), "間隔を過ぎても取り直していない")
	u, err := r.ResolveActor(alice)
	require.NoError(t, err)
	assert.WithinDuration(t, *now, *u.LastFetchedAt, 0)
	assert.False(t, r.actorRefreshFailures.active(u, *now), "成功した後も失敗の記録が残っている")
}

// A host that does not answer is not waited for again for each of its actors.
func TestResolveActor_UnreachableHostBacksOff(t *testing.T) {
	for name, err := range map[string]error{
		"timeout":            fmt.Errorf("fetch: %w", context.DeadlineExceeded),
		"connection refused": fmt.Errorf("fetch: %w", &net.OpError{Op: "dial", Err: errors.New("refused")}),
	} {
		t.Run(name, func(t *testing.T) {
			r, f, _ := newExpiredActorsResolver(t, err)
			for _, uri := range []string{
				expiredActorURI("alice", "down.example"), expiredActorURI("bob", "down.example"), expiredActorURI("carol", "other.example"),
			} {
				_, err := r.ResolveActor(uri)
				require.NoError(t, err)
			}
			assert.Equal(t, []string{expiredActorURI("alice", "down.example"), expiredActorURI("carol", "other.example")}, f.started)
		})
	}
}

// While its refresh is backed off, an actor needs no fetch, so it takes no
// slot of its domain.
func TestResolveSigner_BackedOffActorTakesNoSlot(t *testing.T) {
	r, f, now := newExpiredActorsResolver(t, errors.New("unexpected status: 503"))
	uri := expiredActorURI("alice", "down.example")
	r.actorRefreshFailures.record(&model.User{ID: "alice"}, *now, f.err)
	_, err := r.resolveSignerWith(uri, func(string) (*model.User, error) {
		t.Error("took a slot to resolve an actor that needs no fetch")
		return nil, nil
	})
	require.NoError(t, err)
}

// Without a stored key the signature cannot be checked, so the key is still
// fetched (under its own backoff) while the refresh is backed off.
func TestResolveActor_BackedOffActorWithoutKeyFetchesKey(t *testing.T) {
	r, f, _ := newExpiredActorsResolver(t, errors.New("unexpected status: 503"))
	r.SetPublickeyRepo(memPublickeyStore{})
	uri := expiredActorURI("alice", "down.example")
	_, err := r.ResolveActor(uri)
	require.NoError(t, err)
	f.err = nil
	_, err = r.ResolveActor(uri)
	require.NoError(t, err)
	_, err = r.PublicKeyForActor("alice")
	assert.NoError(t, err)
}

func TestActorRefreshBackoff_Record(t *testing.T) {
	now := time.Now()
	host := "remote.example"
	u := &model.User{ID: "u", Host: &host}
	var b actorRefreshBackoff
	b.record(u, now, ErrHostNotAllowed)
	b.record(u, now, fmt.Errorf("x: %w", ErrLocalActor))
	assert.False(t, b.active(u, now), "取りに行っていないものを失敗に数えた")

	b.record(u, now, context.DeadlineExceeded)
	assert.True(t, b.active(u, now))
	b.record(u, now, nil)
	assert.Empty(t, b.failedAt)
}

func TestActorRefreshBackoff_IsBounded(t *testing.T) {
	now := time.Now()
	var b actorRefreshBackoff
	failure := errors.New("unexpected status: 503")
	for i := range actorRefreshFailuresMax {
		b.record(&model.User{ID: fmt.Sprint("a", i)}, now, failure)
	}
	b.record(&model.User{ID: "b"}, now, failure)
	assert.Len(t, b.failedAt, actorRefreshFailuresMax)
	assert.True(t, b.active(&model.User{ID: "b"}, now))

	// 期限の切れたものがあれば、まとめて捨てる。
	later := now.Add(actorRefreshRetryAfter)
	b.record(&model.User{ID: "c"}, later, failure)
	assert.Len(t, b.failedAt, 1)
	assert.True(t, b.active(&model.User{ID: "c"}, later))
}
