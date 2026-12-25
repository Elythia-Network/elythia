package federation

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// memPublickeyStore is a PublickeyStore over a map.
type memPublickeyStore map[string]string

func (s memPublickeyStore) Upsert(pk *model.UserPublickey) error {
	s[pk.UserID] = pk.KeyPEM
	return nil
}

func (s memPublickeyStore) FindByUserID(userID string) (*model.UserPublickey, error) {
	pem, ok := s[userID]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return &model.UserPublickey{UserID: userID, KeyPEM: pem}, nil
}

func (s memPublickeyStore) FindByKeyID(string) (*model.UserPublickey, error) {
	return nil, repository.ErrNotFound
}

// TestPublicKeyCache_CountIsBounded pins that neither way into the in-memory
// key cache grows it past publicKeyCacheMax, and that a dropped key is still
// served from the database.
func TestPublicKeyCache_CountIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name string
		put  func(r *Resolver, store memPublickeyStore, id string)
	}{
		{"stored after a fetch", func(r *Resolver, _ memPublickeyStore, id string) {
			assert.True(t, r.cachePublicKey(id, "https://remote.example/"+id+"#main-key", "PEM-"+id))
		}},
		{"loaded from the database", func(r *Resolver, store memPublickeyStore, id string) {
			store[id] = "PEM-" + id
			_, err := r.PublicKeyForActor(id)
			assert.NoError(t, err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newRefetchResolver(t, &refetchFetcher{fail: true})
			store := memPublickeyStore{}
			r.SetPublickeyRepo(store)
			for i := range publicKeyCacheMax + 50 {
				tc.put(r, store, fmt.Sprintf("u%d", i))
			}
			assert.Len(t, r.keys, publicKeyCacheMax)
			for i := range publicKeyCacheMax + 50 {
				id := fmt.Sprintf("u%d", i)
				pem, err := r.PublicKeyForActor(id)
				require.NoError(t, err)
				require.Equal(t, "PEM-"+id, pem)
			}
			assert.Len(t, r.keys, publicKeyCacheMax)

			// 既にある鍵の差し替えでは、ほかの鍵を落とさない。
			var known string
			for known = range r.keys {
				break
			}
			require.True(t, r.cachePublicKey(known, "https://remote.example/k", "NEW"))
			assert.Len(t, r.keys, publicKeyCacheMax)
			assert.Equal(t, "NEW", r.keys[known].pem)
		})
	}
}

// TestPublicKeyCache_OversizedKeyIsNotKept pins that a PEM longer than its
// column is kept neither in memory nor in the database, and that it does not
// make the actor document be fetched for every activity.
func TestPublicKeyCache_OversizedKeyIsNotKept(t *testing.T) {
	f := &refetchFetcher{pem: strings.Repeat("A", publicKeyPEMMaxRunes+1)}
	r, now := newRefetchResolver(t, f)
	store := memPublickeyStore{}
	r.SetPublickeyRepo(store)

	user, err := r.ResolveActor(refetchActorURI)
	require.NoError(t, err)
	assert.Empty(t, r.keys)
	assert.Empty(t, store)
	fetched := f.fetches.Load()

	_, err = r.ResolveActor(refetchActorURI)
	require.NoError(t, err)
	assert.Equal(t, fetched, f.fetches.Load(), "fetched again within the backoff")

	*now = now.Add(keyFetchBackoff)
	assert.False(t, r.refreshPublicKey(user.ID, refetchActorURI), "an oversized key was reported as stored")
	assert.Equal(t, fetched+1, f.fetches.Load())
	assert.Empty(t, r.keys)

	// 列に収まる長さなら積む。
	*now = now.Add(keyFetchBackoff)
	f.pem = strings.Repeat("A", publicKeyPEMMaxRunes)
	assert.True(t, r.refreshPublicKey(user.ID, refetchActorURI))
	assert.Equal(t, f.pem, r.keys[user.ID].pem)
	assert.Equal(t, f.pem, store[user.ID])
}

// TestResolveActor_KeyOnlyInDatabaseIsNotFetched pins that a known actor whose
// key is not in memory is served from the database instead of fetching the
// actor document again.
func TestResolveActor_KeyOnlyInDatabaseIsNotFetched(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	f := &refetchFetcher{pem: pub}
	r, now := newRefetchResolver(t, f)
	store := memPublickeyStore{}
	r.SetPublickeyRepo(store)
	user, err := r.ResolveActor(refetchActorURI)
	require.NoError(t, err)
	fetched := f.fetches.Load()

	r.DropLocal()
	*now = now.Add(time.Hour)
	_, err = r.ResolveActor(refetchActorURI)
	require.NoError(t, err)
	assert.Equal(t, fetched, f.fetches.Load(), "fetched a key the database has")
	assert.Equal(t, pub, r.keys[user.ID].pem)

	// DB にも無ければ取り直す。
	r.DropLocal()
	delete(store, user.ID)
	_, err = r.ResolveActor(refetchActorURI)
	require.NoError(t, err)
	assert.Equal(t, fetched+1, f.fetches.Load(), "a missing key was not fetched")
	assert.Equal(t, pub, store[user.ID])
}

// racingPublickeyStore runs during after a row was read and before the caller
// gets it.
type racingPublickeyStore struct {
	memPublickeyStore
	during func()
}

func (s racingPublickeyStore) FindByUserID(userID string) (*model.UserPublickey, error) {
	pk, err := s.memPublickeyStore.FindByUserID(userID)
	s.during()
	return pk, err
}

// TestPublicKeyForActor_KeepsNewerKey pins that a key stored by a fetch while
// the database was being read is neither replaced by the row read before it
// nor dropped with the expired entry.
func TestPublicKeyForActor_KeepsNewerKey(t *testing.T) {
	const keyID = "https://remote.example/a#main-key"
	r := NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
		activitypub.NewURLBuilder("https://example.com"), nil, nil)
	r.SetPublickeyRepo(racingPublickeyStore{memPublickeyStore{"a": "OLD"}, func() {
		assert.True(t, r.cachePublicKey("a", keyID, "NEW"))
	}})
	for range 2 {
		pem, err := r.PublicKeyForActor("a")
		require.NoError(t, err)
		assert.Equal(t, "NEW", pem)
	}

	// 期限切れの entry を見てから落とすまでの間に積まれた鍵も残る。時計は entry を
	// 読んだ後に引かれるので、そこで積む。
	now := time.Now()
	stored := false
	r.SetPublickeyRepo(memPublickeyStore{"a": "OLD"})
	r.SetClock(func() time.Time {
		if !stored {
			stored = true
			r.keysMu.Lock()
			r.keys["a"] = publicKeyEntry{pem: "NEWER", fetchedAt: now.Add(r.actorTTL * 2)}
			r.keysMu.Unlock()
		}
		return now.Add(r.actorTTL * 2)
	})
	pem, err := r.PublicKeyForActor("a")
	require.NoError(t, err)
	assert.Equal(t, "NEWER", pem)
}
