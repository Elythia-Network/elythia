package federation

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

const (
	keyURLActor = "https://gts.example/users/alice"
	keyURL      = keyURLActor + "/main-key"
	keyURLPEM   = "-----BEGIN PUBLIC KEY-----\nFAKE\n-----END PUBLIC KEY-----"
)

// keyURLDocs are the two documents of an actor whose keyId is a path: the
// stub served at the key URL, and the actor itself.
func keyURLDocs() map[string]string {
	head := `{"@context":["https://w3id.org/security/v1","https://www.w3.org/ns/activitystreams"],"id":"` + keyURLActor +
		`","type":"Person","preferredUsername":"alice",`
	key := `"publicKey":{"id":"` + keyURL + `","owner":"` + keyURLActor + `","publicKeyPem":"-----BEGIN PUBLIC KEY-----\nFAKE\n-----END PUBLIC KEY-----"}}`
	return map[string]string{
		keyURL:      head + key,
		keyURLActor: head + `"inbox":"` + keyURLActor + `/inbox",` + key,
	}
}

type keyURLEnv struct {
	r     *Resolver
	f     *countingFixtureFetcher
	users *testutil.MockUserRepository
	keys  *testutil.MockUserPublickeyRepository
}

func newKeyURLEnv(t *testing.T) *keyURLEnv {
	t.Helper()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	e := &keyURLEnv{
		f:     &countingFixtureFetcher{docs: keyURLDocs(), calls: map[string]int{}},
		users: testutil.NewMockUserRepository(),
		keys:  testutil.NewMockUserPublickeyRepository(),
	}
	e.r = NewResolverNilDeps(e.users, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"), e.f, idGen)
	e.r.SetPublickeyRepo(e.keys)
	return e
}

// addAlice stores the actor, fetched at fetchedAt, with the given keyId.
func (e *keyURLEnv) addAlice(fetchedAt time.Time, keyID string) {
	host, uri := "gts.example", keyURLActor
	e.users.Users["alice"] = &model.User{ID: "alice", Username: "alice", UsernameLower: "alice", Host: &host, URI: &uri, LastFetchedAt: &fetchedAt}
	e.keys.Keys["alice"] = &model.UserPublickey{UserID: "alice", KeyID: keyID, KeyPEM: keyURLPEM}
}

// 鍵の URL が返すのは inbox の無い文書なので、id の指す actor を取りに行く。2 回目
// からは保存した鍵の keyId で引けるので、どこにも取りに行かない。
func TestResolveActor_KeyURLOfUnknownActor(t *testing.T) {
	e := newKeyURLEnv(t)
	for range 3 {
		u, err := e.r.ResolveActor(keyURL)
		require.NoError(t, err)
		require.NotNil(t, u.URI)
		assert.Equal(t, keyURLActor, *u.URI)
		require.NotNil(t, u.Inbox)
		assert.Equal(t, keyURLActor+"/inbox", *u.Inbox)
		pem, err := e.r.PublicKeyForKeyID(u.ID, keyURL)
		require.NoError(t, err)
		assert.Equal(t, keyURLPEM, pem)
	}
	assert.Len(t, e.users.Users, 1)
	assert.Equal(t, 1, e.f.count(keyURL))
	assert.Equal(t, 1, e.f.count(keyURLActor))
}

// 期限の切れた actor は、鍵の URL ではなく actor の URI から取り直す。
func TestResolveActor_KeyURLRefreshesFromTheActorURI(t *testing.T) {
	e := newKeyURLEnv(t)
	e.addAlice(time.Now().Add(-2*DefaultActorTTL), keyURL)
	u, err := e.r.ResolveActor(keyURL)
	require.NoError(t, err)
	assert.Equal(t, "alice", u.ID)
	assert.Zero(t, e.f.count(keyURL))
	assert.Equal(t, 1, e.f.count(keyURLActor))
	require.NotNil(t, u.Inbox)
	assert.Equal(t, keyURLActor+"/inbox", *u.Inbox)
}

// 鍵の URL を知らないだけの既知の actor は、文書の id で引いた行を返す。
func TestResolveActor_KeyURLOfKnownActorWithAnotherKey(t *testing.T) {
	e := newKeyURLEnv(t)
	e.addAlice(time.Now(), keyURLActor+"/old-key")
	u, err := e.r.ResolveActor(keyURL)
	require.NoError(t, err)
	assert.Equal(t, "alice", u.ID)
	assert.Len(t, e.users.Users, 1)
	assert.Zero(t, e.f.count(keyURLActor))
}

// 引けなかっただけの失敗は、知らない actor にしない (inbox が再試行する)。
func TestResolveActor_KeyURLLookupFailureIsRetried(t *testing.T) {
	t.Run("key lookup", func(t *testing.T) {
		e := newKeyURLEnv(t)
		e.keys.FindByKeyIDErr = errors.New("db down")
		_, err := e.r.ResolveActor(keyURL)
		require.ErrorIs(t, err, ErrLookupUnavailable)
		assert.Zero(t, e.f.count(keyURL))
	})
	t.Run("lookup of the actor the stub names", func(t *testing.T) {
		e := newKeyURLEnv(t)
		e.users.FindByURIHook = func(uri string) error {
			if uri == keyURLActor {
				return errors.New("db down")
			}
			return nil
		}
		_, err := e.r.ResolveActor(keyURL)
		require.ErrorIs(t, err, ErrLookupUnavailable)
		assert.Zero(t, e.f.count(keyURLActor))
	})
}

// keyId と持ち主のホストが違う行、持ち主のいない行は使わない。
func TestFindKnownActor_IgnoresUnusableKeyRows(t *testing.T) {
	e := newKeyURLEnv(t)
	e.addAlice(time.Now(), "https://other.example/key")
	_, _, err := e.r.findKnownActor("https://other.example/key")
	assert.ErrorIs(t, err, testutil.ErrNotFound)

	e.keys.Keys["gone"] = &model.UserPublickey{UserID: "gone", KeyID: "https://gts.example/users/gone/main-key"}
	_, _, err = e.r.findKnownActor("https://gts.example/users/gone/main-key")
	assert.ErrorIs(t, err, testutil.ErrNotFound)
}

// inbox の無い文書を辿るのは 1 回だけで、行も作らない。
func TestResolveActor_KeyURLStubWithoutActor(t *testing.T) {
	e := newKeyURLEnv(t)
	e.f.docs[keyURLActor] = e.f.docs[keyURL]
	_, err := e.r.ResolveActor(keyURL)
	require.ErrorIs(t, err, ErrInvalidActor)
	assert.Equal(t, 1, e.f.count(keyURL))
	assert.Equal(t, 1, e.f.count(keyURLActor))
	assert.Empty(t, e.users.Users)
}
