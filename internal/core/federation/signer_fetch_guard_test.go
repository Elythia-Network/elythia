package federation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

func TestSignerFetchDomain(t *testing.T) {
	for _, tc := range []struct{ name, uri, want string }{
		{"registrable domain", "https://a.b.remote.example/users/x", "remote.example"},
		{"port and case are ignored", "https://A.Remote.Example:8443/x", "remote.example"},
		{"multi-label suffix", "https://a.remote.co.jp/x", "remote.co.jp"},
		{"private suffix counts as one domain", "https://a.b.duckdns.org/x", "duckdns.org"},
		{"private suffix under a multi-label suffix", "https://a.blogspot.co.uk/x", "blogspot.co.uk"},
		{"IPv4", "https://192.0.2.1:3000/x", "192.0.2.1"},
		{"IPv6", "https://[2001:db8::1]/x", "2001:db8::1"},
		{"single label", "https://remote/x", "remote"},
		{"unparsable", "https://a b/\x7f", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, signerFetchDomain(tc.uri))
		})
	}
}

// TestSignerFetchGuard pins the slots per domain, how long a caller waits for
// one, and that a finished domain leaves nothing behind.
func TestSignerFetchGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g signerFetchGuard
		var releases []func()
		for range signerFetchPerDomain {
			release, ok := g.acquire("slow.example")
			require.True(t, ok)
			releases = append(releases, release)
		}
		other, ok := g.acquire("other.example")
		require.True(t, ok, "another domain shares the slots")
		other()

		start := time.Now()
		_, ok = g.acquire("slow.example")
		assert.False(t, ok)
		assert.Equal(t, signerFetchWait, time.Since(start), "a freshly full domain is waited for")

		start = time.Now()
		_, ok = g.acquire("slow.example")
		assert.False(t, ok)
		assert.Zero(t, time.Since(start), "a domain full for signerFetchWait is not waited for")

		// 枠が空けば取れ、もう一度埋まったら、待ちはそこから数え直す。
		releases[0]()
		release, ok := g.acquire("slow.example")
		require.True(t, ok)
		releases[0] = release
		go func() {
			time.Sleep(signerFetchWait / 2)
			releases[1]()
		}()
		start = time.Now()
		release, ok = g.acquire("slow.example")
		require.True(t, ok, "a slot freed during the wait was not taken")
		assert.Equal(t, signerFetchWait/2, time.Since(start))
		releases[1] = release

		start = time.Now()
		_, ok = g.acquire("slow.example")
		assert.False(t, ok)
		assert.Equal(t, signerFetchWait, time.Since(start), "the wait does not start over when a slot is handed over")

		for _, release := range releases {
			release()
		}
		assert.Empty(t, g.domains)
	})
}

// TestSignerFetchGuard_BurstWaits pins that of many callers arriving at once,
// the ones beyond the slots wait signerFetchWait instead of giving up on a
// fullSince that has not been written yet.
func TestSignerFetchGuard_BurstWaits(t *testing.T) {
	for range 200 {
		synctest.Test(t, func(t *testing.T) {
			var g signerFetchGuard
			var wg sync.WaitGroup
			var taken, early atomic.Int32
			done := make(chan struct{})
			for range signerFetchPerDomain * 8 {
				wg.Go(func() {
					start := time.Now()
					release, ok := g.acquire("slow.example")
					if !ok {
						if time.Since(start) < signerFetchWait {
							early.Add(1)
						}
						return
					}
					taken.Add(1)
					<-done
					release()
				})
			}
			time.Sleep(2 * signerFetchWait)
			assert.EqualValues(t, signerFetchPerDomain, taken.Load())
			assert.Zero(t, early.Load(), "a caller gave up without waiting")
			close(done)
			wg.Wait()
			assert.Empty(t, g.domains)
		})
	}
}

// TestSignerFetchGuard_SlotHandedAtTheDeadline pins that a slot handed over at
// the moment the wait ends is not lost: whichever wins, all slots are free
// again at the end.
func TestSignerFetchGuard_SlotHandedAtTheDeadline(t *testing.T) {
	for range 200 {
		synctest.Test(t, func(t *testing.T) {
			var g signerFetchGuard
			var wg sync.WaitGroup
			for range signerFetchPerDomain {
				release, ok := g.acquire("slow.example")
				require.True(t, ok)
				wg.Go(func() {
					time.Sleep(signerFetchWait)
					release()
				})
			}
			for range signerFetchPerDomain {
				wg.Go(func() {
					if release, ok := g.acquire("slow.example"); ok {
						release()
					}
				})
			}
			wg.Wait()
			assert.Empty(t, g.domains)
		})
	}
}

var errSlowActor = errors.New("the slow server gave up")

// slowActorFetcher serves an actor document for every URI. The ones on
// slow.example block until release is closed, and then fail.
type slowActorFetcher struct {
	pem     string
	release chan struct{}
	err     error // returned instead of an actor, if set
	mu      sync.Mutex
	started []string
}

func (f *slowActorFetcher) FetchObject(uri string) ([]byte, error) {
	f.mu.Lock()
	f.started = append(f.started, uri)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if strings.Contains(uri, "slow.example") {
		select {
		case <-f.release:
		default:
			<-f.release
			return nil, errSlowActor
		}
	}
	return []byte(fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%[1]q,"type":"Person",
		"preferredUsername":"alice","inbox":"%[1]s/inbox","publicKey":{"id":"%[1]s#main-key","owner":%[1]q,"publicKeyPem":%[2]q}}`,
		uri, f.pem)), nil
}

func (f *slowActorFetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.started)
}

// TestResolveSigner_SlowDomainIsBounded pins that a domain that does not
// answer holds at most signerFetchPerDomain callers, whether they ask for
// different actors or the same one, and that the others are told to retry.
func TestResolveSigner_SlowDomainIsBounded(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		uri  func(i int) string
	}{
		{"different actors on different hosts", func(i int) string { return fmt.Sprintf("https://h%d.slow.example/users/u%d", i, i) }},
		{"the same actor", func(int) string { return "https://slow.example/users/u" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &slowActorFetcher{pem: pub, release: make(chan struct{})}
				r := NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
					activitypub.NewURLBuilder("https://example.com"), f, nil)
				r.idGen, _ = id.NewGenerator("aidx")

				var wg sync.WaitGroup
				for i := range signerFetchPerDomain {
					wg.Go(func() {
						_, err := r.ResolveSigner(tc.uri(i))
						assert.ErrorIs(t, err, errSlowActor)
					})
				}
				synctest.Wait()

				start := time.Now()
				_, err := r.ResolveSigner(tc.uri(100))
				assert.ErrorIs(t, err, ErrLookupUnavailable, "a busy domain must be retried, not dropped")
				_, err = r.RefetchPublicKey("someone", tc.uri(101))
				assert.ErrorIs(t, err, ErrLookupUnavailable)
				assert.LessOrEqual(t, time.Since(start), signerFetchWait)

				// 応答する相手は待たない。
				start = time.Now()
				_, err = r.ResolveSigner("https://fast.example/users/alice")
				assert.NoError(t, err)
				assert.Zero(t, time.Since(start))

				close(f.release)
				wg.Wait()
				_, err = r.ResolveSigner(tc.uri(100))
				assert.NoError(t, err)
			})
		})
	}
}

// TestResolveSigner_KnownActorOnBusyDomain pins that an actor this server
// already knows is still resolved while its domain has no slot, expired or not.
func TestResolveSigner_KnownActorOnBusyDomain(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		f := &slowActorFetcher{pem: pub}
		r := NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
			activitypub.NewURLBuilder("https://example.com"), f, nil)
		r.idGen, _ = id.NewGenerator("aidx")
		r.SetPublickeyRepo(memPublickeyStore{})
		now := time.Now()
		r.SetClock(func() time.Time { return now })
		const uri = "https://known.example/users/alice"
		want, err := r.ResolveSigner(uri)
		require.NoError(t, err)

		var releases []func()
		for range signerFetchPerDomain {
			release, ok := r.signerFetches.acquire("known.example")
			require.True(t, ok)
			releases = append(releases, release)
		}
		fetched := f.count()
		start := time.Now()
		got, err := r.ResolveSigner(uri)
		require.NoError(t, err)
		assert.Equal(t, want.ID, got.ID)
		assert.Zero(t, time.Since(start), "a fresh actor waited for a slot")

		now = now.Add(DefaultActorTTL + time.Minute)
		got, err = r.ResolveSigner(uri)
		require.NoError(t, err, "an expired actor on a busy domain must fall back to the stored row")
		assert.Equal(t, want.ID, got.ID)
		assert.Equal(t, fetched, f.count())

		// 枠が空けば、期限切れの actor は今までどおり取り直す。
		for _, release := range releases {
			release()
		}
		_, err = r.ResolveSigner(uri)
		require.NoError(t, err)
		assert.Equal(t, fetched+1, f.count(), "an expired actor was not refreshed")
	})
}

// TestResolveSigner_RefusesLikeResolveActor pins that the URIs ResolveActor
// refuses are refused the same way.
func TestResolveSigner_RefusesLikeResolveActor(t *testing.T) {
	r, _ := newRefetchResolver(t, &refetchFetcher{fail: true})
	_, err := r.ResolveSigner("https://example.com/users/local")
	assert.ErrorIs(t, err, ErrLocalActor)
	_, err = r.ResolveSigner("https://remote.example/users/a#main-key")
	assert.ErrorIs(t, err, ErrResolveFragment)
}

// TestRefetchPublicKey_JoinersHoldSlots pins that callers waiting for the
// refetch of one actor are bounded too.
func TestRefetchPublicKey_JoinersHoldSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &refetchFetcher{fail: true, hold: make(chan struct{})}
		r, _ := newRefetchResolver(t, f)
		var wg sync.WaitGroup
		for range signerFetchPerDomain {
			wg.Go(func() {
				_, err := r.RefetchPublicKey("alice", refetchActorURI)
				assert.NoError(t, err)
			})
		}
		synctest.Wait()
		_, err := r.RefetchPublicKey("alice", refetchActorURI)
		assert.ErrorIs(t, err, ErrLookupUnavailable)
		close(f.hold)
		wg.Wait()

		// 取得が終わった後は、枠が埋まっていても間隔の中の答えを返す。
		for range signerFetchPerDomain {
			release, ok := r.signerFetches.acquire("remote.example")
			require.True(t, ok)
			defer release()
		}
		ok, err := r.RefetchPublicKey("alice", refetchActorURI)
		assert.NoError(t, err)
		assert.False(t, ok)
	})
}

// keyIDPublickeyStore also answers FindByKeyID.
type keyIDPublickeyStore struct {
	memPublickeyStore
	owner map[string]string // keyId -> user id
}

func (s keyIDPublickeyStore) Upsert(pk *model.UserPublickey) error {
	s.owner[pk.KeyID] = pk.UserID
	return s.memPublickeyStore.Upsert(pk)
}

func (s keyIDPublickeyStore) FindByKeyID(keyID string) (*model.UserPublickey, error) {
	id, ok := s.owner[keyID]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return s.FindByUserID(id)
}

// TestResolveSigner_KnownByKeyURL pins that a signer whose keyId is a URL of
// its own, without a fragment, is recognised by the stored key: it takes no
// slot while fresh, and the stored row serves when the domain is busy.
func TestResolveSigner_KnownByKeyURL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const uri = "https://known.example/users/alice"
		f := &slowActorFetcher{}
		users := testutil.NewMockUserRepository()
		r := NewResolverNilDeps(users, testutil.NewMockNoteRepository(),
			activitypub.NewURLBuilder("https://example.com"), f, nil)
		fetchedAt := time.Now()
		host, actorURI := "known.example", uri
		alice := &model.User{ID: "alice", Username: "alice", Host: &host, URI: &actorURI, LastFetchedAt: &fetchedAt}
		require.NoError(t, users.Create(alice))
		r.SetPublickeyRepo(keyIDPublickeyStore{memPublickeyStore{"alice": "PEM"}, map[string]string{uri + "/main-key": "alice"}})
		for range signerFetchPerDomain {
			release, ok := r.signerFetches.acquire("known.example")
			require.True(t, ok)
			defer release()
		}
		start := time.Now()
		got, err := r.ResolveSigner(uri + "/main-key")
		require.NoError(t, err)
		assert.Equal(t, "alice", got.ID)
		assert.Zero(t, time.Since(start), "a fresh signer waited for a slot")

		time.Sleep(DefaultActorTTL + time.Minute)
		got, err = r.ResolveSigner(uri + "/main-key")
		require.NoError(t, err, "an expired signer on a busy domain must fall back to the stored row")
		assert.Equal(t, "alice", got.ID)
		assert.Zero(t, f.count())

		_, err = r.ResolveSigner(uri + "/other-key")
		assert.ErrorIs(t, err, ErrSignerFetchBusy)
	})
}

// TestResolveActorViaRelay_TakesSlot pins that the creator of an activity a
// relay delivered is fetched within the same bound.
func TestResolveActorViaRelay_TakesSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &slowActorFetcher{}
		r := NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
			activitypub.NewURLBuilder("https://example.com"), f, nil)
		r.idGen, _ = id.NewGenerator("aidx")
		for range signerFetchPerDomain {
			release, ok := r.signerFetches.acquire("busy.example")
			require.True(t, ok)
			defer release()
		}
		_, err := r.ResolveActorViaRelay("https://busy.example/users/ghost")
		assert.ErrorIs(t, err, ErrSignerFetchBusy)
		assert.Zero(t, f.count())
	})
}

// holdingTransport answers 401 after holding the request: signedIn when it is
// signed, an hour otherwise.
type holdingTransport struct{ signedIn time.Duration }

func (h holdingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	hold := time.Hour
	if req.Header.Get("Signature") != "" {
		hold = h.signedIn
	}
	select {
	case <-time.After(hold):
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

// TestAPFetcher_BudgetCoversUnsignedRetry pins that the signed attempt and the
// unsigned retry share one time budget.
func TestAPFetcher_BudgetCoversUnsignedRetry(t *testing.T) {
	priv, _, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://local.example/actor#main-key", priv)
	require.NoError(t, err)

	for _, tc := range []struct {
		name     string
		signedIn time.Duration // how long the server holds the signed request
		signer   SignerProvider
	}{
		{"signed request never answered", time.Hour, fixedSigner{key: key}},
		{"unsigned retry never answered", apFetchBudget * 3 / 4, fixedSigner{key: key}},
		{"the signer used up the budget", 0, fixedSigner{delay: apFetchBudget}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hc := &http.Client{Transport: holdingTransport{tc.signedIn}}
				f := NewAPFetcher(activitypub.NewClient(hc, "test"))
				f.SetSigner(tc.signer)
				start := time.Now()
				_, _, err := f.FetchObjectWithFinalURL("https://remote.example/users/a")
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, apFetchBudget, time.Since(start))
			})
		})
	}
}

// fixedSigner is a SignerProvider that returns key after delay, or an error
// when key is nil.
type fixedSigner struct {
	key   *activitypub.PrivateKey
	delay time.Duration
}

func (s fixedSigner) Signer() (*activitypub.PrivateKey, error) {
	time.Sleep(s.delay)
	if s.key == nil {
		return nil, ErrNoSigner
	}
	return s.key, nil
}

// TestResolveSigner_KnownWithoutKeyOnBusyDomain pins that a stored actor whose
// key is unknown is put off, not returned: the LD-Signature check has no way to
// fetch the key afterwards, and would drop the activity.
func TestResolveSigner_KnownWithoutKeyOnBusyDomain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, f := newStoredSignerResolver(t, memPublickeyStore{})
		for range signerFetchPerDomain {
			release, ok := r.signerFetches.acquire("known.example")
			require.True(t, ok)
			defer release()
		}
		_, err := r.ResolveSigner("https://known.example/users/alice")
		assert.ErrorIs(t, err, ErrSignerFetchBusy)
		assert.Zero(t, f.count())
	})
}

// TestResolveSigner_ExpiredKnownByKeyURL pins that an expired actor found by
// the URL of its key is fetched by its own URI, and that the stored row is used
// when that fails.
func TestResolveSigner_ExpiredKnownByKeyURL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const uri = "https://known.example/users/alice"
		r, f := newStoredSignerResolver(t, keyIDPublickeyStore{memPublickeyStore{"alice": "PEM"}, map[string]string{uri + "/main-key": "alice"}})
		f.err = errSlowActor
		time.Sleep(DefaultActorTTL + time.Minute)
		got, err := r.ResolveSigner(uri + "/main-key")
		require.NoError(t, err)
		assert.Equal(t, "alice", got.ID)
		assert.Equal(t, []string{uri}, f.started)
	})
}

// newStoredSignerResolver returns a resolver that knows alice@known.example,
// fetched just now, and the keys in keys.
func newStoredSignerResolver(t *testing.T, keys PublickeyStore) (*Resolver, *slowActorFetcher) {
	t.Helper()
	f := &slowActorFetcher{}
	users := testutil.NewMockUserRepository()
	r := NewResolverNilDeps(users, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"), f, nil)
	host, uri, now := "known.example", "https://known.example/users/alice", time.Now()
	require.NoError(t, users.Create(&model.User{ID: "alice", Username: "alice", Host: &host, URI: &uri, LastFetchedAt: &now}))
	r.SetPublickeyRepo(keys)
	return r, f
}
