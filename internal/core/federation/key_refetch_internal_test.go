package federation

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

const refetchActorURI = "https://remote.example/users/alice"

// refetchFetcher serves alice's actor document with pem, counts the fetches,
// and can hold every fetch until release is closed.
type refetchFetcher struct {
	mu      sync.Mutex
	pem     string
	fail    bool
	fetches atomic.Int32
	hold    chan struct{}
}

func (f *refetchFetcher) FetchObject(uri string) ([]byte, error) {
	f.fetches.Add(1)
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail || uri != refetchActorURI {
		return nil, errors.New("fetch failed")
	}
	return []byte(fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person",
		"preferredUsername":"alice","inbox":%q,"publicKey":{"id":%q,"owner":%q,"publicKeyPem":%q}}`,
		refetchActorURI, refetchActorURI+"/inbox", refetchActorURI+"#main-key", refetchActorURI, f.pem)), nil
}

func newRefetchResolver(t *testing.T, f *refetchFetcher) (*Resolver, *time.Time) {
	t.Helper()
	r := NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
		activitypub.NewURLBuilder("https://example.com"), f, nil)
	r.idGen, _ = id.NewGenerator("aidx")
	now := time.Unix(1_900_000_000, 0)
	r.SetClock(func() time.Time { return now })
	return r, &now
}

// refetch is RefetchPublicKey for tests in which the domain's slots never run
// out.
func refetch(r *Resolver, actorID, actorURI string) bool {
	ok, err := r.RefetchPublicKey(actorID, actorURI)
	if err != nil {
		panic(err)
	}
	return ok
}

// 検証に失敗した後の取り直しは、actor ごとに keyRefetchInterval に 1 回まで (#4437)。
// 間隔の中は取得しないが、直前の取り直しが成功していれば確かめ直させる。
func TestRefetchPublicKey_OncePerInterval(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	f := &refetchFetcher{pem: pub}
	r, now := newRefetchResolver(t, f)

	require.True(t, refetch(r, "alice", refetchActorURI))
	assert.Equal(t, int32(1), f.fetches.Load())
	got, err := r.PublicKeyForActor("alice")
	require.NoError(t, err)
	assert.Equal(t, pub, got, "the refetched key is not stored")

	assert.True(t, refetch(r, "alice", refetchActorURI), "a recent successful refetch must let the caller verify again")
	assert.Equal(t, int32(1), f.fetches.Load(), "refetched again within the interval")

	*now = now.Add(keyRefetchInterval)
	assert.True(t, refetch(r, "alice", refetchActorURI))
	assert.Equal(t, int32(2), f.fetches.Load(), "not refetched after the interval")

	assert.False(t, refetch(r, "", refetchActorURI))
	assert.False(t, refetch(r, "alice", ""))
	assert.Equal(t, int32(2), f.fetches.Load())
}

// 取り直しに失敗したら false を返し、間隔の中はもう取りに行かない (偽の署名を送り
// 付けられても、相手のサーバーへの取得は増えない)。
func TestRefetchPublicKey_FailureIsThrottled(t *testing.T) {
	f := &refetchFetcher{fail: true}
	r, _ := newRefetchResolver(t, f)
	assert.False(t, refetch(r, "alice", refetchActorURI))
	// 取得の失敗の backoff (keyFetchFailures) を消しても、間引きだけで止まること。
	r.keysMu.Lock()
	delete(r.keyFetchFailures, "alice")
	r.keysMu.Unlock()
	assert.False(t, refetch(r, "alice", refetchActorURI))
	assert.Equal(t, int32(1), f.fetches.Load())
}

// 同じ actor の取り直しが同時に来たら、取得は 1 回にまとめ、全員に結果を返す。
func TestRefetchPublicKey_ConcurrentCallsShareOneFetch(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	f := &refetchFetcher{pem: pub, hold: make(chan struct{})}
	r, _ := newRefetchResolver(t, f)

	const n = 8
	var wg sync.WaitGroup
	results := make([]bool, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = refetch(r, "alice", refetchActorURI)
		}()
	}
	require.Eventually(t, func() bool { return f.fetches.Load() == 1 }, 5*time.Second, time.Millisecond)
	close(f.hold)
	wg.Wait()
	assert.Equal(t, int32(1), f.fetches.Load())
	for i, ok := range results {
		assert.True(t, ok, "caller %d", i)
	}
}

// actor を取り込んだ記録が溜まりすぎたら、間隔を過ぎたものを落とす。
func TestKeyRefetchGuard_RememberPrunes(t *testing.T) {
	var g keyRefetchGuard
	old := time.Unix(1_900_000_000, 0)
	for i := range keyRefetchPruneAt {
		g.remember(fmt.Sprintf("u%d", i), old)
	}
	require.Len(t, g.last, keyRefetchPruneAt)
	g.remember("fresh", old.Add(keyRefetchInterval))
	assert.Len(t, g.last, 1, "the expired records were not dropped")
}

// actor を取り込んだ直後 (鍵を取ってきたところ) に検証に失敗しても、相手への取得を
// 重ねない。保存した鍵で確かめ直させる。
func TestRefetchPublicKey_SkipsRightAfterTheActorWasFetched(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	f := &refetchFetcher{pem: pub}
	r, _ := newRefetchResolver(t, f)
	r.cachePublicKey("alice", refetchActorURI+"#main-key", pub)
	assert.True(t, refetch(r, "alice", refetchActorURI))
	assert.Zero(t, f.fetches.Load(), "fetched again right after the actor was fetched")
}

// Ed25519 の鍵だけを出す相手も、取り直して保存した鍵で確かめ直させる。
func TestRefetchPublicKey_Ed25519OnlyActor(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	mk, err := activitypub.EncodeEd25519Multikey(pub)
	require.NoError(t, err)
	f := &ed25519OnlyFetcher{multibase: mk}
	r := NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
		activitypub.NewURLBuilder("https://example.com"), f, nil)
	assert.True(t, refetch(r, "alice", refetchActorURI))
}

// ed25519OnlyFetcher serves alice with an Ed25519 assertionMethod and no
// publicKey.
type ed25519OnlyFetcher struct{ multibase string }

func (f *ed25519OnlyFetcher) FetchObject(string) ([]byte, error) {
	return []byte(fmt.Sprintf(`{"@context":["https://www.w3.org/ns/activitystreams","https://w3id.org/security/multikey/v1"],
		"id":%q,"type":"Person","preferredUsername":"alice","inbox":%q,
		"assertionMethod":[{"id":%q,"type":"Multikey","controller":%q,"publicKeyMultibase":%q}]}`,
		refetchActorURI, refetchActorURI+"/inbox", refetchActorURI+"#ed25519-key", refetchActorURI, f.multibase)), nil
}

// 掃くのは間隔に 1 回まで。間隔のうちは、件数が多くても全件を走査しない。
func TestKeyRefetchGuard_SweepsOncePerInterval(t *testing.T) {
	var g keyRefetchGuard
	base := time.Unix(1_900_000_000, 0)
	for i := range keyRefetchPruneAt {
		g.remember(fmt.Sprintf("a%d", i), base)
	}
	g.remember("first", base.Add(keyRefetchInterval)) // 掃く (a* は期限切れ)
	require.Len(t, g.last, 1)
	for i := range keyRefetchPruneAt {
		g.remember(fmt.Sprintf("b%d", i), base)
	}
	g.remember("second", base.Add(keyRefetchInterval+time.Second))
	assert.Len(t, g.last, keyRefetchPruneAt+2, "swept again within the interval")
	// 間隔の後は掃く。残るのは期限内の second と、新しい third だけ (first も期限切れ)。
	g.remember("third", base.Add(2*keyRefetchInterval))
	assert.ElementsMatch(t, []string{"second", "third"}, keys(g.last), "not swept after the interval")
}

// 取り直しの取得が失敗しても、同時に走った別の経路 (actor の取り直し) が残した成功の
// 記録は上書きしない。後から来た呼び出しは、その鍵で確かめ直せる。
func TestRefetchPublicKey_FailureKeepsAConcurrentSuccess(t *testing.T) {
	f := &refetchFetcher{fail: true, hold: make(chan struct{})}
	r, now := newRefetchResolver(t, f)
	done := make(chan bool)
	go func() { done <- refetch(r, "alice", refetchActorURI) }()
	require.Eventually(t, func() bool { return f.fetches.Load() == 1 }, 5*time.Second, time.Millisecond)
	r.keyRefetch.remember("alice", *now) // 取得の途中に、別の経路が鍵を保存した
	close(f.hold)
	assert.True(t, <-done, "the key another path stored was not verified again")
	assert.True(t, refetch(r, "alice", refetchActorURI), "the concurrent success was overwritten")
	assert.Equal(t, int32(1), f.fetches.Load())
}

func keys(m map[string]keyRefetch) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// nopExtraKeys is a PublickeyExtraStore that stores nothing.
type nopExtraKeys struct{}

func (nopExtraKeys) Upsert(*model.UserPublickeyExtra) error { return nil }
func (nopExtraKeys) FindByUserAndKeyID(string, string) (*model.UserPublickeyExtra, error) {
	return nil, repository.ErrNotFound
}
func (nopExtraKeys) ListByUserID(string) ([]model.UserPublickeyExtra, error) { return nil, nil }
func (nopExtraKeys) DeleteByKeyID(string, string) error                      { return nil }

// Ed25519 の鍵を保存したときも取り直しの記録を残す。Ed25519 の鍵だけを出す相手は
// cachePublicKey を通らないので、取り込んだ直後の検証の失敗で取得を重ねないために要る。
func TestRefetchPublicKey_SkipsRightAfterEd25519KeysWereStored(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	mk, err := activitypub.EncodeEd25519Multikey(pub)
	require.NoError(t, err)
	f := &refetchFetcher{fail: true}
	r, _ := newRefetchResolver(t, f)
	r.SetPublickeyExtraRepo(nopExtraKeys{})
	r.cacheAssertionMethods("alice", refetchActorURI, activitypub.MultikeyList{Keys: []activitypub.Multikey{{
		ID: refetchActorURI + "#ed25519-key", Controller: refetchActorURI, PublicKeyMultibase: mk,
	}}})
	assert.True(t, refetch(r, "alice", refetchActorURI))
	assert.Zero(t, f.fetches.Load())
}
