package federation_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type keyFetchErrorLog struct {
	mu      sync.Mutex
	entries []federrlog.Entry
}

func (r *keyFetchErrorLog) Record(e federrlog.Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, e)
}

func (r *keyFetchErrorLog) reasons() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, e.Reason)
	}
	return out
}

// 鍵を取り直すための actor の取得に失敗したら、key_fetch として残す (#4419)。
// backoff の間は取りに行かないので、記録も増えない。
func TestKeyFetchFailureIsRecorded(t *testing.T) {
	repo := testutil.NewMockUserRepository()
	uri := "https://remote.example/users/alice"
	now := time.Now()
	repo.Users["existing"] = &model.User{ID: "existing", Username: "alice", URI: &uri, LastFetchedAt: &now}
	idGen, _ := id.NewGenerator("aidx")
	r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"),
		&stubFetcher{err: errors.New("dial tcp 192.0.2.1:443: connect: connection refused")}, idGen)
	log := &keyFetchErrorLog{}
	r.SetFederationErrorRecorder(log)

	_, err := r.ResolveActor(uri)
	require.NoError(t, err, "鍵の取り直しの失敗は今までどおり伝えない")
	_, err = r.ResolveActor(uri)
	require.NoError(t, err)

	require.Len(t, log.entries, 1, "backoff の間は記録も増えない")
	e := log.entries[0]
	assert.Equal(t, federrlog.DirectionKeyFetch, e.Direction)
	assert.Equal(t, federrlog.ReasonKeyFetchFailed, e.Reason)
	assert.Equal(t, "remote.example", e.Host)
	assert.Equal(t, uri, e.ActorURI)
	assert.True(t, e.Verified, "こちらが取りに行った actor")
	assert.Error(t, e.Err)
}

// 連合しないホスト (ブロック・許可リストの外) と自ホストの actor は、取りに行って
// いないので残さない (#4419)。
func TestKeyFetchNotAllowedHostIsNotRecorded(t *testing.T) {
	cases := map[string]struct {
		uri     string
		blocker *stubHostBlocker
	}{
		"blocked host":          {"https://remote.example/users/alice", &stubHostBlocker{blocked: map[string]bool{"remote.example": true}}},
		"outside the allowlist": {"https://remote.example/users/alice", &stubHostBlocker{disallowed: map[string]bool{"remote.example": true}}},
		"self host":             {"https://example.com/users/alice", &stubHostBlocker{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, repo, _ := newGatedResolver(t, sampleActor, tc.blocker)
			now := time.Now()
			uri := tc.uri
			repo.Users["existing"] = &model.User{ID: "existing", Username: "alice", URI: &uri, LastFetchedAt: &now}
			log := &keyFetchErrorLog{}
			r.SetFederationErrorRecorder(log)
			_, _ = r.ResolveActor(uri)
			// 鍵を引く経路 (refreshPublicKey) も通す。
			_, _ = r.ResolveActorByKeyID(uri + "#main-key")
			assert.Empty(t, log.entries)
		})
	}
}

// 取り直した actor の id が別のホストを指すものは keyid_host_mismatch。
func TestKeyFetchHostMismatchIsRecorded(t *testing.T) {
	repo := testutil.NewMockUserRepository()
	uri := "https://remote.example/users/alice"
	now := time.Now()
	repo.Users["existing"] = &model.User{ID: "existing", Username: "alice", URI: &uri, LastFetchedAt: &now}
	idGen, _ := id.NewGenerator("aidx")
	// remote.example の URL から evil.example の id の文書が返る。
	r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"),
		&stubFetcher{body: []byte(`{"@context":"https://www.w3.org/ns/activitystreams","id":"https://evil.example/users/alice","type":"Person","preferredUsername":"alice","inbox":"https://evil.example/users/alice/inbox"}`)}, idGen)
	log := &keyFetchErrorLog{}
	r.SetFederationErrorRecorder(log)

	_, err := r.ResolveActor(uri)
	require.NoError(t, err)
	assert.Equal(t, []string{federrlog.ReasonKeyIDHostMismatch}, log.reasons())
}

// どちらの鍵も読めない actor は key_unreadable。Ed25519 の鍵だけを出す actor は
// 不正ではないので残さない。
func TestKeyFetchUnreadableKeyIsRecorded(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	mb, err := activitypub.EncodeEd25519Multikey(pub)
	require.NoError(t, err)
	cases := map[string]struct {
		body string
		want []string
	}{
		"no key at all": {
			body: `{"@context":"https://www.w3.org/ns/activitystreams","id":"https://remote.example/users/alice","type":"Person","preferredUsername":"alice","inbox":"https://remote.example/users/alice/inbox"}`,
			want: []string{federrlog.ReasonKeyUnreadable},
		},
		"Ed25519 only": {
			body: `{"@context":"https://www.w3.org/ns/activitystreams","id":"https://remote.example/users/alice","type":"Person","preferredUsername":"alice","inbox":"https://remote.example/users/alice/inbox",
				"assertionMethod":[{"id":"https://remote.example/users/alice#ed25519-key","type":"Multikey","controller":"https://remote.example/users/alice","publicKeyMultibase":"` + mb + `"}]}`,
			want: []string{},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo := testutil.NewMockUserRepository()
			uri := "https://remote.example/users/alice"
			now := time.Now()
			repo.Users["existing"] = &model.User{ID: "existing", Username: "alice", URI: &uri, LastFetchedAt: &now}
			idGen, _ := id.NewGenerator("aidx")
			r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"),
				&stubFetcher{body: []byte(tc.body)}, idGen)
			r.SetPublickeyExtraRepo(&stubPublickeyExtraRepo{})
			log := &keyFetchErrorLog{}
			r.SetFederationErrorRecorder(log)

			_, err := r.ResolveActor(uri)
			require.NoError(t, err)
			assert.Equal(t, tc.want, log.reasons())
		})
	}
}

// assertionMethod の keyId が actor と別のホストのもの、読めない鍵のものは残す。
// 同じホストの読める鍵は残さない。
func TestKeyFetchAssertionMethodProblemsAreRecorded(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	mb, err := activitypub.EncodeEd25519Multikey(pub)
	require.NoError(t, err)
	body := `{ "@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://evil.example/users/mal",
		"type": "Person",
		"preferredUsername": "mal",
		"inbox": "https://evil.example/users/mal/inbox",
		"publicKey": {"id": "https://evil.example/users/mal#main-key", "owner": "https://evil.example/users/mal", "publicKeyPem": "-----BEGIN PUBLIC KEY-----\nFAKE\n-----END PUBLIC KEY-----"},
		"assertionMethod": [
			{"id": "https://evil.example/users/mal#ed25519-key", "type": "Multikey", "controller": "https://evil.example/users/mal", "publicKeyMultibase": "` + mb + `"},
			{"id": "https://victim.example/users/alice#x9z", "type": "Multikey", "controller": "https://victim.example/users/alice", "publicKeyMultibase": "` + mb + `"},
			{"id": "https://evil.example/users/mal#broken", "type": "Multikey", "controller": "https://evil.example/users/mal", "publicKeyMultibase": "zNOTAKEY"}
		]
	}`
	r, _ := newResolver(t, body, nil)
	r.SetPublickeyExtraRepo(&stubPublickeyExtraRepo{})
	log := &keyFetchErrorLog{}
	r.SetFederationErrorRecorder(log)

	_, err = r.ResolveActor("https://evil.example/users/mal")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{federrlog.ReasonKeyIDHostMismatch, federrlog.ReasonKeyUnreadable}, log.reasons())
	for _, e := range log.entries {
		assert.Equal(t, federrlog.DirectionKeyFetch, e.Direction)
		assert.Equal(t, "evil.example", e.Host, "相手は actor のホスト")
		assert.Equal(t, "https://evil.example/users/mal", e.ActorURI)
	}
}

// 列に収まらない公開鍵は key_unreadable として残す。
func TestKeyFetchOversizedKeyIsRecorded(t *testing.T) {
	repo := testutil.NewMockUserRepository()
	idGen, _ := id.NewGenerator("aidx")
	body := oversizedKeyActor("main-key", longPEM())
	r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"),
		&stubFetcher{body: []byte(body)}, idGen)
	r.SetPublickeyRepo(testutil.NewMockUserPublickeyRepository())
	log := &keyFetchErrorLog{}
	r.SetFederationErrorRecorder(log)

	_, err := r.ResolveActor("https://remote.example/users/alice")
	require.NoError(t, err)
	assert.Equal(t, []string{federrlog.ReasonKeyUnreadable}, log.reasons())
	assert.Equal(t, "https://remote.example/users/alice", log.entries[0].ActorURI)
}

func longPEM() string {
	b := make([]byte, 4097)
	for i := range b {
		b[i] = 'A'
	}
	return string(b)
}

// 鍵を取り直す actor が 404・410 (消えた) なら残さない。ほかの status は残し、status も添える。
func TestKeyFetchGoneIsNotRecorded(t *testing.T) {
	for status, recorded := range map[int]bool{404: false, 410: false, 502: true} {
		repo := testutil.NewMockUserRepository()
		uri := "https://remote.example/users/alice"
		now := time.Now()
		repo.Users["existing"] = &model.User{ID: "existing", Username: "alice", URI: &uri, LastFetchedAt: &now}
		idGen, _ := id.NewGenerator("aidx")
		r := federation.NewResolverNilDeps(repo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"),
			&stubFetcher{err: &activitypub.StatusError{StatusCode: status, Status: "x", URL: uri}}, idGen)
		log := &keyFetchErrorLog{}
		r.SetFederationErrorRecorder(log)
		_, _ = r.ResolveActor(uri)
		if !recorded {
			assert.Empty(t, log.entries, "status %d", status)
			continue
		}
		require.Len(t, log.entries, 1)
		assert.Equal(t, status, log.entries[0].HTTPStatus)
	}
}
