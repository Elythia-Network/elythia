package inbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	corefollowing "github.com/elythia-network/elythia/internal/core/following"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	emiddleware "github.com/labstack/echo/v5/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubFetcher returns canned actor JSON.
type stubFetcher struct {
	body []byte
}

func (s *stubFetcher) FetchObject(_ string) ([]byte, error) {
	return s.body, nil
}

func actorBody(pubKeyPEM string) string {
	return `{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://remote.example/users/alice",
		"type": "Person",
		"preferredUsername": "alice",
		"name": "Alice",
		"inbox": "https://remote.example/users/alice/inbox",
		"publicKey": {
			"id": "https://remote.example/users/alice#main-key",
			"owner": "https://remote.example/users/alice",
			"publicKeyPem": "` + escapeJSON(pubKeyPEM) + `"
		}
	}`
}

func escapeJSON(s string) string {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r == '\n' {
			out = append(out, '\\', 'n')
		} else {
			out = append(out, byte(r))
		}
	}
	return string(out)
}

func newHandler(t *testing.T, pubKeyPEM string) (*Handler, *testutil.MockUserRepository, *testutil.MockFollowingRepository) {
	t.Helper()
	repo := testutil.NewMockUserRepository()
	noteRepo := testutil.NewMockNoteRepository()
	followingRepo := testutil.NewMockFollowingRepository()
	idGen, _ := id.NewGenerator("aidx")
	urls := activitypub.NewURLBuilder("https://example.com")
	resolver := federation.NewResolver(repo, noteRepo, urls, &stubFetcher{body: []byte(actorBody(pubKeyPEM))}, idGen,
		nil, nil, nil, nil, nil, nil)
	followingSvc := corefollowing.NewService(repo, followingRepo, testutil.NewMockFollowRequestRepository(), idGen, nil, nil, nil, nil)
	processor := federation.NewProcessor(resolver, followingSvc, nil, nil, repo, noteRepo, "", nil, nil)
	return NewHandler(resolver, processor, "", nil, nil), repo, followingRepo
}

func newPost(t *testing.T, body []byte) (*echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "https://example.com/inbox", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	return e.NewContext(req, rec), rec
}

type localFederationObserverStub struct {
	available bool
	err       error
	recorded  []string
}

func (s *localFederationObserverStub) IsExternallyAvailable(user *model.User) bool {
	return s.available
}

func (s *localFederationObserverStub) ObserveExternalReference(userID, reason, host string) (bool, error) {
	s.recorded = append(s.recorded, userID+":"+reason+":"+host)
	return s.err == nil, s.err
}

func TestInbox_LocalOnlySharedInboxTargetIsNotInspectedBeforeAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", FederationStatus: model.FederationStatusOff}
	observer := &localFederationObserverStub{available: false}
	h.SetLocalFederationObserver(observer)
	h.SetUserRepo(repo)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob","to":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, observer.recorded)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
}

func TestInbox_DoesNotRecordBodyTargetBeforeSignatureAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", FederationStatus: model.FederationStatusOn}
	observer := &localFederationObserverStub{available: true}
	h.SetLocalFederationObserver(observer)
	h.SetUserRepo(repo)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob","to":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, observer.recorded)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
}
func TestInbox_LocalOnlyNoteTargetIsNotInspectedBeforeAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	noteRepo := testutil.NewMockNoteRepository()
	noteRepo.Notes["locked-note"] = &model.Note{ID: "locked-note", UserID: "bob", LocalOnly: true}
	h.SetNoteRepo(noteRepo)
	h.SetUserRepo(repo)
	observer := &localFederationObserverStub{available: true}
	h.SetLocalFederationObserver(observer)

	body := []byte(`{"type":"Like","actor":"https://remote.example/users/alice","object":"https://example.com/notes/locked-note"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, observer.recorded)
}

func TestInbox_BodyNoteOwnerIsNotObservedBeforeAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	noteRepo := testutil.NewMockNoteRepository()
	noteRepo.Notes["public-note"] = &model.Note{ID: "public-note", UserID: "bob"}
	h.SetNoteRepo(noteRepo)
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", FederationStatus: model.FederationStatusOn}
	h.SetUserRepo(repo)
	observer := &localFederationObserverStub{available: true}
	h.SetLocalFederationObserver(observer)

	body := []byte(`{"type":"Like","actor":"https://remote.example/users/alice","object":"https://example.com/notes/public-note"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, observer.recorded)
}

func TestInbox_BodyObservationDoesNotRunBeforeAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", FederationStatus: model.FederationStatusOn}
	h.SetUserRepo(repo)
	observer := &localFederationObserverStub{available: true, err: errors.New("observation failed")}
	h.SetLocalFederationObserver(observer)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, observer.recorded)
}

func TestInbox_KnownExternalReferenceIsNotRecordedAgain(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	observedAt := time.Now()
	repo.Users["bob"] = &model.User{
		ID: "bob", Username: "bob", FederationStatus: model.FederationStatusOn,
		FirstExternalReferenceAt: &observedAt,
	}
	h.SetUserRepo(repo)
	observer := &localFederationObserverStub{available: true}
	h.SetLocalFederationObserver(observer)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, observer.recorded)
}

func TestInbox_NoteLookupDoesNotRunBeforeAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	noteRepo := testutil.NewMockNoteRepository()
	noteRepo.FindErr = errors.New("note lookup failed")
	h.SetNoteRepo(noteRepo)
	h.SetUserRepo(repo)
	h.SetLocalFederationObserver(&localFederationObserverStub{available: true})

	body := []byte(`{"type":"Like","actor":"https://remote.example/users/alice","object":"https://example.com/notes/missing"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_HappyPathFollow(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, followingRepo := newHandler(t, pub)

	// 受信側 bob を登録
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	c, rec := newPost(t, body)
	// Echoはリクエストボディをコピーするのでサイン用にreqに直接アクセス
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	// Hostヘッダはサーバ側で復元する必要がある
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Len(t, followingRepo.Followings, 1)
}

func TestInbox_UnsupportedActivity(t *testing.T) {
	priv, pub, _ := activitypub.GenerateRSAKeypair()
	key, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	h, _, _ := newHandler(t, pub)

	body := []byte(`{"type":"Like","actor":"https://remote.example/users/alice"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	// Unsupportedでも 202 Accepted
	assert.Equal(t, http.StatusAccepted, rec.Code)
}

type rejectUnrelated struct{}

func (rejectUnrelated) RejectUnrelatedNotes() bool { return true }

// 関係の無い投稿として捨てたもの (#4433) も、未対応の activity と同じく 202 を返す。
// 送り直させても結果は変わらない。
func TestInbox_UnrelatedNoteIsAccepted(t *testing.T) {
	priv, pub, _ := activitypub.GenerateRSAKeypair()
	key, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	h, _, _ := newHandler(t, pub)
	h.processor.SetUnrelatedNotePolicy(rejectUnrelated{}, nil)

	body := []byte(`{"id":"https://remote.example/creates/1","type":"Create","actor":"https://remote.example/users/alice",` +
		`"object":{"id":"https://remote.example/notes/1","type":"Note","attributedTo":"https://remote.example/users/alice",` +
		`"content":"spam","to":["https://www.w3.org/ns/activitystreams#Public"]}}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
}

func TestInbox_BadJSON(t *testing.T) {
	priv, pub, _ := activitypub.GenerateRSAKeypair()
	key, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	h, _, _ := newHandler(t, pub)

	body := []byte(`{not json`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestInbox_MissingSignature(t *testing.T) {
	_, pub, _ := activitypub.GenerateRSAKeypair()
	h, _, _ := newHandler(t, pub)

	body := []byte(`{"type":"Follow","actor":"x"}`)
	c, rec := newPost(t, body)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_InvalidSignature(t *testing.T) {
	_, pub, _ := activitypub.GenerateRSAKeypair()
	priv2, _, _ := activitypub.GenerateRSAKeypair()
	wrongKey, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv2)

	h, _, _ := newHandler(t, pub)

	body := []byte(`{"type":"Follow","actor":"x"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, wrongKey, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_HostHeaderEmpty(t *testing.T) {
	priv, pub, _ := activitypub.GenerateRSAKeypair()
	key, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	h, _, _ := newHandler(t, pub)

	body := []byte(`{"type":"Like","actor":"https://remote.example/users/alice"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	// Host を消す → handler 側で req.Host から復元される
	req.Header.Del("Host")
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
}

// readErrReader is an io.Reader that returns an error.
type readErrReader struct{}

func (readErrReader) Read(_ []byte) (int, error) { return 0, assertErrSentinel }

var assertErrSentinel = newSentinelErr("read fail")

type sentinelErr struct{ msg string }

func (e *sentinelErr) Error() string { return e.msg }
func newSentinelErr(s string) error  { return &sentinelErr{msg: s} }

// errorFetcher always errors so the resolver fails.
type errorFetcher struct{}

func (errorFetcher) FetchObject(_ string) ([]byte, error) {
	return nil, assertErrSentinel
}

func TestInbox_ResolverError(t *testing.T) {
	repo := testutil.NewMockUserRepository()
	noteRepo := testutil.NewMockNoteRepository()
	followingRepo := testutil.NewMockFollowingRepository()
	idGen, _ := id.NewGenerator("aidx")
	urls := activitypub.NewURLBuilder("https://example.com")
	resolver := federation.NewResolver(repo, noteRepo, urls, errorFetcher{}, idGen,
		nil, nil, nil, nil, nil, nil)
	followingSvc := corefollowing.NewService(repo, followingRepo, testutil.NewMockFollowRequestRepository(), idGen, nil, nil, nil, nil)
	processor := federation.NewProcessor(resolver, followingSvc, nil, nil, repo, noteRepo, "", nil, nil)
	h := NewHandler(resolver, processor, "", nil, nil)

	priv, _, _ := activitypub.GenerateRSAKeypair()
	key, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)

	body := []byte(`{"type":"Follow","actor":"x"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_PublicKeyMissing(t *testing.T) {
	// Pre-populate user with a URI so resolver hits cached path. The fetcher
	// errors out → refreshPublicKey silently fails → keys map stays empty.
	// PublicKeyForActor then returns an error inside verifySignature.
	repo := testutil.NewMockUserRepository()
	uri := "https://remote.example/users/alice"
	repo.Users["alice"] = &model.User{ID: "alice", Username: "alice", URI: &uri}

	noteRepo := testutil.NewMockNoteRepository()
	followingRepo := testutil.NewMockFollowingRepository()
	idGen, _ := id.NewGenerator("aidx")
	urls := activitypub.NewURLBuilder("https://example.com")
	resolver := federation.NewResolver(repo, noteRepo, urls, errorFetcher{}, idGen,
		nil, nil, nil, nil, nil, nil)
	followingSvc := corefollowing.NewService(repo, followingRepo, testutil.NewMockFollowRequestRepository(), idGen, nil, nil, nil, nil)
	processor := federation.NewProcessor(resolver, followingSvc, nil, nil, repo, noteRepo, "", nil, nil)
	h := NewHandler(resolver, processor, "", nil, nil)

	priv, _, _ := activitypub.GenerateRSAKeypair()
	key, _ := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// stubBlocker is a HostBlockChecker that returns true for matching host names.
// disallowed simulates federation mode "specified" / "none". 既定 (zero-value)
// では allow-all。
type stubBlocker struct {
	blocked     map[string]bool
	disallowed  map[string]bool
	fedDisabled bool
}

func (s *stubBlocker) IsBlocked(host string) bool { return s.blocked[host] }
func (s *stubBlocker) IsAllowed(host string) bool { return !s.disallowed[host] }
func (s *stubBlocker) FederationDisabled() bool   { return s.fedDisabled }

func TestInbox_BlockedHost(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}
	h.hostBlocker = &stubBlocker{blocked: map[string]bool{"remote.example": true}}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// federation: specified で allowlist 外 host からの inbound は 403 で reject
// される (#536)。blocked と独立した経路。
// actorBody は固定で host=remote.example を返すので disallowed もそれに合わせる。
func TestInbox_DisallowedHost(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}
	// blocked は空のまま、disallowed (= specified モードで allowlist 外) を
	// シミュレート。これだけで 403 reject されること = allowlist enforcement
	// が deliver path と独立に inbox path にも入ったこと。
	h.hostBlocker = &stubBlocker{disallowed: map[string]bool{"remote.example": true}}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusForbidden, rec.Code,
		"federation policy excluded host must be rejected with 403")
}

// stubInstanceTracker captures MarkRequestReceived calls.
type stubInstanceTracker struct {
	hosts []string
}

func (s *stubInstanceTracker) MarkRequestReceived(host string) error {
	s.hosts = append(s.hosts, host)
	return nil
}

func TestInbox_TouchesInstance(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}
	tracker := &stubInstanceTracker{}
	h.SetInstanceTracker(tracker)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	require.Len(t, tracker.hosts, 1)
	assert.Equal(t, "remote.example", tracker.hosts[0])
}

func TestInbox_TouchesInstanceTrackerNoOpWithoutTracker(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
}

// stubChartHook captures inbox chart events.
type stubChartHook struct {
	hosts []string
}

func (s *stubChartHook) OnInboxReceived(host string) {
	s.hosts = append(s.hosts, host)
}

func TestInbox_FiresChartHook(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}
	hook := &stubChartHook{}
	h.SetChartHook(hook)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	require.Len(t, hook.hosts, 1)
	assert.Equal(t, "remote.example", hook.hosts[0])
}

func TestInbox_BlockedHostDoesNotApplyWithoutChecker(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.NotEqual(t, http.StatusForbidden, rec.Code)
}

func TestInbox_BodyReadError(t *testing.T) {
	_, pub, _ := activitypub.GenerateRSAKeypair()
	h, _, _ := newHandler(t, pub)

	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "https://example.com/inbox", readErrReader{})
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// recordingEnqueuer captures EnqueueInbox calls so async-mode tests can
// assert that the handler dispatches the activity to the queue instead of
// running Process synchronously (#534).
type recordingEnqueuer struct {
	calls []queue.InboxPayload
	err   error
}

func (r *recordingEnqueuer) EnqueueInbox(_ context.Context, p queue.InboxPayload) error {
	if r.err != nil {
		return r.err
	}
	r.calls = append(r.calls, p)
	return nil
}

// enqueuer を入れた後は Inbox は Process / verifySignature を呼ばずに
// EnqueueInbox に委譲する (#565)。followingRepo に書き込みが起きないこと、
// enqueuer が body と signature 関連 header を受け取ること、HTTP は 202
// Accepted を返すことを確認する。worker 側の verify に必要な Method /
// Path / Headers (Signature / Date / Host / Digest) が payload に含まれて
// いることも検証。
func TestInbox_AsyncMode_DispatchesToQueue(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, followingRepo := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq

	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	require.Len(t, enq.calls, 1, "activity should be enqueued, not processed synchronously")
	got := enq.calls[0]
	assert.JSONEq(t, string(body), string(got.Body))
	assert.Equal(t, http.MethodPost, got.Method)
	assert.Equal(t, "/inbox", got.Path)
	assert.NotEmpty(t, got.Headers["Signature"], "Signature header must be captured")
	assert.NotEmpty(t, got.Headers["Date"], "Date header must be captured")
	assert.NotEmpty(t, got.Headers["Digest"], "Digest header must be captured")
	assert.Empty(t, followingRepo.Followings, "Process should NOT have been invoked synchronously")
}

// An activity wrapped in a one-element array (#1185) is accepted, and the queued
// body is the one received, because the worker verifies its digest again. A
// batch and a wrapped activity without an actor are still refused.
func TestInbox_AsyncMode_SingletonArray(t *testing.T) {
	const act = `{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`
	for _, tt := range []struct {
		name string
		body string
		want int
	}{
		{"one element", "[" + act + "]", http.StatusAccepted},
		{"two elements", "[" + act + "," + act + "]", http.StatusBadRequest},
		{"no actor", `[{"type":"Follow","object":"https://example.com/users/bob"}]`, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			priv, pub, err := activitypub.GenerateRSAKeypair()
			require.NoError(t, err)
			key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
			require.NoError(t, err)
			h, repo, _ := newHandler(t, pub)
			enq := &recordingEnqueuer{}
			h.enqueuer = enq
			repo.Users["bob"] = &model.User{ID: "bob", Username: "bob"}

			body := []byte(tt.body)
			c, rec := newPost(t, body)
			req := c.Request()
			require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
			req.Host = "example.com"

			require.NoError(t, h.Inbox(c))
			assert.Equal(t, tt.want, rec.Code)
			if tt.want != http.StatusAccepted {
				assert.Empty(t, enq.calls)
				return
			}
			require.Len(t, enq.calls, 1)
			assert.Equal(t, tt.body, string(enq.calls[0].Body))
		})
	}
}

// 非同期経路は、送り元の IP を正規化してジョブに載せる (#4339)。記録は worker が
// 署名を確かめた後に行うので、ここでは載せるだけ。
func TestInbox_AsyncMode_CarriesRemoteIP(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"
	// 大文字とゼロの揃っていない IPv6 は、正規化した形で載る。
	req.RemoteAddr = "[2001:DB8::0001]:44321"

	require.NoError(t, h.Inbox(c))
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Len(t, enq.calls, 1)
	assert.Equal(t, "2001:db8::1", enq.calls[0].RemoteIP)
}

// 非同期経路は query 込みの RequestURI を積む。worker と同じく placeholder
// host で組み直した request で、送信側の署名 (path + query) が検証できること
// (本家 7c9c38c04a)。URL.Path だけを積むと query が落ちて署名が合わない。
func TestInbox_AsyncMode_PathKeepsQuery(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "https://example.com/inbox?x=1", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Len(t, enq.calls, 1)
	got := enq.calls[0]
	assert.Equal(t, "/inbox?x=1", got.Path)

	rebuilt, err := http.NewRequest(got.Method, "http://placeholder"+got.Path, bytes.NewReader(got.Body))
	require.NoError(t, err)
	for k, v := range got.Headers {
		rebuilt.Header.Set(k, v)
	}
	require.NoError(t, activitypub.VerifyRequest(rebuilt, pub))
}

// signature ヘッダ無しは即 401。RSA verify は走らないので fast path 成立。
func TestInbox_AsyncMode_RejectsMissingSignatureHeader(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq

	body := []byte(`{"type":"Follow"}`)
	c, rec := newPost(t, body)
	c.Request().Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, enq.calls, "no enqueue when signature header is missing")
}

// queue 障害時は 500 を返して上流に retry を促す (202 で握り潰すと
// activity が silent drop される)。
func TestInbox_AsyncMode_EnqueueFailureReturns500(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	h.enqueuer = &recordingEnqueuer{err: errors.New("redis down")}

	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// --- #1949 inbox admission (digest body integrity + host binding) ---

func TestInbox_TamperedBodyRejected(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)

	original := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	tampered := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/eve"}`)

	c, rec := newPost(t, tampered)
	req := c.Request()
	// Digest は original の hash で署名するが、reader には tampered を流す。
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(original), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_DigestNotSignedRejected(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	// Digest header は正しく付くが、署名対象ヘッダに digest を含めない。
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_HostMismatchRejected(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	h.expectedHost = "example.com"

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "evil.example"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestInbox_RejectedAdmissionDoesNotObserveBodyTargets(t *testing.T) {
	for _, mode := range []string{"unsigned", "bad digest", "bad host"} {
		t.Run(mode, func(t *testing.T) {
			priv, pub, err := activitypub.GenerateRSAKeypair()
			require.NoError(t, err)
			key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
			require.NoError(t, err)
			h, repo, _ := newHandler(t, pub)
			h.expectedHost = "example.com"
			repo.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
			h.SetUserRepo(repo)
			observer := &localFederationObserverStub{available: true}
			h.SetLocalFederationObserver(observer)
			body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
			c, rec := newPost(t, body)
			req := c.Request()
			if mode != "unsigned" {
				digestBody := body
				if mode == "bad digest" {
					digestBody = []byte("different body")
				}
				require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(digestBody), []string{"(request-target)", "date", "host", "digest"}))
			}
			req.Host = "example.com"
			if mode == "bad host" {
				req.Host = "evil.example"
			}
			require.NoError(t, h.Inbox(c))
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Empty(t, observer.recorded)
		})
	}
}

func TestInbox_PathTargetIsObservedBeforeAdmission(t *testing.T) {
	h, repo, _ := newHandler(t, "")
	repo.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
	h.SetUserRepo(repo)
	observer := &localFederationObserverStub{available: true}
	h.SetLocalFederationObserver(observer)
	c, rec := newPost(t, []byte(`{"type":"Follow"}`))
	c.SetPathValues(echo.PathValues{{Name: "id", Value: "bob"}})
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, []string{"bob:inbox:"}, observer.recorded)
}
func TestInbox_AdmittedBodyTargetsAreCheckedAndObserved(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		setup      func(*Handler, *testutil.MockUserRepository, *testutil.MockNoteRepository)
		wantStatus int
		wantSeen   []string
	}{
		{
			name: "public note observes owner",
			body: `{"type":"Like","actor":"https://remote.example/users/alice","object":"https://example.com/notes/public-note"}`,
			setup: func(h *Handler, users *testutil.MockUserRepository, notes *testutil.MockNoteRepository) {
				notes.Notes["public-note"] = &model.Note{ID: "public-note", UserID: "bob"}
				users.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
			},
			wantStatus: http.StatusAccepted,
			wantSeen:   []string{"bob:inbox:remote.example"},
		},
		{
			name: "local-only note rejected",
			body: `{"type":"Like","actor":"https://remote.example/users/alice","object":"https://example.com/notes/private-note"}`,
			setup: func(_ *Handler, _ *testutil.MockUserRepository, notes *testutil.MockNoteRepository) {
				notes.Notes["private-note"] = &model.Note{ID: "private-note", UserID: "bob", LocalOnly: true}
			},
			wantStatus: http.StatusNotFound,
		},
		{
			name: "note lookup failure is server error",
			body: `{"type":"Like","actor":"https://remote.example/users/alice","object":"https://example.com/notes/failing-note"}`,
			setup: func(_ *Handler, _ *testutil.MockUserRepository, notes *testutil.MockNoteRepository) {
				notes.FindErr = errors.New("database unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "off user rejected",
			body: `{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`,
			setup: func(_ *Handler, users *testutil.MockUserRepository, _ *testutil.MockNoteRepository) {
				users.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOff}
			},
			wantStatus: http.StatusNotFound,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			priv, pub, err := activitypub.GenerateRSAKeypair()
			require.NoError(t, err)
			key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
			require.NoError(t, err)
			h, users, _ := newHandler(t, pub)
			h.expectedHost = "example.com"
			enq := &recordingEnqueuer{}
			h.enqueuer = enq
			notes := testutil.NewMockNoteRepository()
			h.SetNoteRepo(notes)
			h.SetUserRepo(users)
			observer := &localFederationObserverStub{available: tc.name != "off user rejected"}
			h.SetLocalFederationObserver(observer)
			tc.setup(h, users, notes)
			c, rec := newPost(t, []byte(tc.body))
			req := c.Request()
			require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest([]byte(tc.body)), []string{"(request-target)", "date", "host", "digest"}))
			req.Host = "example.com"
			require.NoError(t, h.Inbox(c))
			assert.Equal(t, tc.wantStatus, rec.Code)
			assert.Equal(t, tc.wantSeen, observer.recorded)
			if tc.wantStatus == http.StatusAccepted {
				assert.Len(t, enq.calls, 1)
			} else {
				assert.Empty(t, enq.calls)
			}
		})
	}
}

type failingNthInboxUserRepo struct {
	*testutil.MockUserRepository
	calls  int
	failAt int
}

func (r *failingNthInboxUserRepo) FindByID(id string) (*model.User, error) {
	r.calls++
	if r.calls == r.failAt {
		return nil, errors.New("user lookup failed")
	}
	return r.MockUserRepository.FindByID(id)
}

func (r *failingNthInboxUserRepo) FindManyByIDs(ids []string) ([]*model.User, error) {
	r.calls++
	if r.calls == r.failAt {
		return nil, errors.New("user lookup failed")
	}
	return r.MockUserRepository.FindManyByIDs(ids)
}

// observeBodyTargets reads the references of body the way Inbox does and
// passes them to observeLocalInboxBodyTargets.
func observeBodyTargets(h *Handler, body []byte, host string) error {
	_, users, notes := h.resolver.ScanInboxBody(body)
	return h.observeLocalInboxBodyTargets(users, notes, host)
}

func TestInbox_BodyReferencePreflightFinishesBeforeObservation(t *testing.T) {
	h, baseRepo, _ := newHandler(t, "")
	baseRepo.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
	baseRepo.Users["carol"] = &model.User{ID: "carol", FederationStatus: model.FederationStatusOn}
	repo := &failingNthInboxUserRepo{MockUserRepository: baseRepo, failAt: 1}
	h.SetUserRepo(repo)
	observer := &localFederationObserverStub{available: true}
	h.SetLocalFederationObserver(observer)
	body := []byte(`{"actor":"https://example.com/users/bob","object":"https://example.com/users/carol"}`)
	assert.Error(t, observeBodyTargets(h, body, "remote.example"))
	assert.Empty(t, observer.recorded, "all body lookups must finish before the first observation")
}
func TestInbox_BodyTargetsAreBoundedAndSemantic(t *testing.T) {
	t.Run("over limit before lookup", func(t *testing.T) {
		h, repo, _ := newHandler(t, "")
		repo.FindErr = errors.New("body targets must not be looked up")
		h.SetUserRepo(repo)
		h.SetLocalFederationObserver(&localFederationObserverStub{available: true})
		refs := make([]string, maxInboxBodyReferences+1)
		for i := range refs {
			refs[i] = fmt.Sprintf(`"https://example.com/users/user-%d"`, i)
		}
		body := []byte(fmt.Sprintf(`{"actor":"https://remote.example/users/alice","object":[%s]}`, strings.Join(refs, ",")))
		assert.ErrorIs(t, observeBodyTargets(h, body, "remote.example"), errLocalInboxTooManyReferences)
	})

	t.Run("deduplicate canonical refs and ignore ordinary links", func(t *testing.T) {
		h, repo, _ := newHandler(t, "")
		repo.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
		repo.Users["channel"] = &model.User{ID: "channel", FederationStatus: model.FederationStatusOff}
		observer := &localFederationObserverStub{available: true}
		h.SetUserRepo(repo)
		h.SetLocalFederationObserver(observer)
		body := []byte(`{"actor":"https://example.com/users/bob","object":["https://example.com/users/bob","https://example.com/users/bob/followers"],"content":"https://example.com/users/channel https://example.com/notes/missing"}`)
		assert.NoError(t, observeBodyTargets(h, body, "remote.example"))
		assert.Equal(t, []string{"bob:inbox:remote.example"}, observer.recorded)
	})
}
func TestInbox_HostSignedAndMatchAccepted(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, repo, followingRepo := newHandler(t, pub)
	h.expectedHost = "example.com"

	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Len(t, followingRepo.Followings, 1)
}

// #2069 (upstream #17558): 受付は actor を持つ object のみ通す (#4276 から
// ScanInboxBody が参照の走査と一緒に判定する)。
func TestBodyHasActor(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"string actor", `{"type":"Create","actor":"https://r/u/a"}`, true},
		{"embedded object actor", `{"type":"Create","actor":{"id":"https://r/u/a"}}`, true},
		{"no actor key", `{"type":"Create","object":{}}`, false},
		{"null actor", `{"type":"Create","actor":null}`, false},
		{"not an object (array)", `[{"actor":"x"}]`, false},
		{"not json", `garbage`, false},
		// 空文字列・数値・真偽値は actor を名指せない。worker の authorizeActor が
		// 落とすのと同じ入力を、enqueue する前に弾く (2026-10-31 の監査)。
		{"empty actor string", `{"actor":""}`, false},
		{"numeric actor", `{"actor":123}`, false},
		{"boolean actor", `{"actor":true}`, false},
		{"array actor is left to the worker", `{"actor":["https://r/u/a"]}`, true},
		{"actor with surrounding space", `{"actor": "https://r/u/a" }`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, _ := activitypub.ScanInboxBody("https://example.com", []byte(tc.body))
			assert.Equal(t, tc.want, got)
		})
	}
}

// #1958: inbox route の 64KB body limit。upstream ActivityPubServerService の
// bodyLimit: 1024*64 相当。署名検証前に巨大 body を弾く DoS 対策で、超過時は
// upstream fastify と同じ 413 を返す。
func TestInbox_BodyLimit(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)

	e := echo.New()
	// router.go と同じ wiring (BodyLimit("64KiB")=65536 + handler)。
	e.POST("/inbox", h.Inbox, emiddleware.BodyLimit(64<<10))

	serve := func(body []byte, chunked bool) int {
		req := httptest.NewRequest(http.MethodPost, "https://example.com/inbox", bytes.NewReader(body))
		req.Header.Set("Host", "example.com")
		if chunked {
			// Content-Length を消して limitedReader 経路 (read 中の 413) を通す。
			req.ContentLength = -1
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}

	big := bytes.Repeat([]byte("a"), 64*1024+1)   // 64KB 超
	atLimit := bytes.Repeat([]byte("a"), 64*1024) // ちょうど 64KB (許容)
	small := []byte(`{"actor":"https://remote.example/users/x"}`)

	// Content-Length > 64KB → BodyLimit が即時 413 (handler 未到達)。
	assert.Equal(t, http.StatusRequestEntityTooLarge, serve(big, false), "Content-Length 超過は 413")
	// chunked (Content-Length 不明) で 64KB 超 → handler が limitedReader の 413 を伝播。
	assert.Equal(t, http.StatusRequestEntityTooLarge, serve(big, true), "chunked 超過も 413")
	// ちょうど 64KB は通過 (413 にならない、署名なしで admission が 401 になるが 413 ではない)。
	assert.NotEqual(t, http.StatusRequestEntityTooLarge, serve(atLimit, false), "64KB ちょうどは許容")
	// 小さい body は 413 にならない。
	assert.NotEqual(t, http.StatusRequestEntityTooLarge, serve(small, false))
}

// #1959: federation mode が "none" のとき inbox は最前段で 403 を返す (upstream
// ActivityPubServerService.inbox の federation==='none' gate)。署名の有無に依らず、
// body を読む前に gate する (per-actor IsAllowed より前)。
func TestInbox_FederationDisabled(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	h.hostBlocker = &stubBlocker{fedDisabled: true}

	// 署名なしの素の body でも、federation gate が先に効いて 403 (401 ではない)。
	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	c.Request().Host = "example.com"
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusForbidden, rec.Code, "federation=none は最前段で 403")
}

// federation 有効時 (fedDisabled=false) は gate を素通りし通常の admission に進む
// (gate が誤って常時 403 にしないことの確認)。
func TestInbox_FederationEnabled_NotGated(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}
	h.hostBlocker = &stubBlocker{fedDisabled: false}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"
	require.NoError(t, h.Inbox(c))
	assert.NotEqual(t, http.StatusForbidden, rec.Code, "federation 有効時は gate を素通り")
}

// 署名済みリクエストの再投函が時間で止まること。**Date は署名対象なので
// 差し替えれば署名が壊れる** — 古い Date のまま署名して、捕まえた配送をそのまま
// 投げ直す形を再現する。
//
// 単体の検査は activitypub 側にあるが、ここは**配線**を固定する。
// VerifyInboxAdmission の引数は date も digest も string なので、順序を取り違えても
// コンパイルは通り、digest 側が壊れないほうの取り違えは他のテストで気づけない。
func TestInbox_RejectsStaleSignedDate(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, followingRepo := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	c, rec := newPost(t, body)
	req := c.Request()
	// SignRequest は Date が既にあれば触らないので、古い値のまま署名される。
	req.Header.Set("Date", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body),
		[]string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, followingRepo.Followings, "弾いた活動が処理されてはいけない")
}

// **未署名の `X-Date` で clockSkew を迂回できないこと (#3037)。**
//
// `X-Date` は普通どの peer も署名しないので、捕まえたリクエストに新しい値を
// 足すだけで検査を通せた — 署名は元の `Date` に対して作られているのでそのまま
// 通り、`Digest` も body も変わらないので他の検査も全部通る。つまり一度
// 盗聴できた配送を**永久に再投函**できた。
func TestInbox_UnsignedXDateDoesNotBypassSkew(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, followingRepo := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	c, rec := newPost(t, body)
	req := c.Request()
	req.Header.Set("Date", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body),
		[]string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"
	// 署名した**後**に足す = 署名対象ではない。
	req.Header.Set("X-Date", time.Now().UTC().Format(http.TimeFormat))

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "未署名の X-Date で再投函が通っている")
	assert.Empty(t, followingRepo.Followings, "弾いた活動が処理されてはいけない")
}

// **署名済みの `X-Date` は従来どおり優先される。** これが無いと
// 「X-Date を一律で無視する」実装でも上のテストが通る。署名しているなら
// 値を差し替えられない (署名が壊れる) ので、優先しても窓は閉じたまま。
func TestInbox_SignedXDateIsStillHonoured(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, repo, _ := newHandler(t, pub)
	bobURI := "https://example.com/users/bob"
	repo.Users["bob"] = &model.User{ID: "bob", Username: "bob", URI: &bobURI}

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	c, rec := newPost(t, body)
	req := c.Request()
	// Date は古いまま、X-Date に現在時刻を入れて**両方署名する**。
	req.Header.Set("Date", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	req.Header.Set("X-Date", time.Now().UTC().Format(http.TimeFormat))
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body),
		[]string{"(request-target)", "date", "x-date", "host", "digest"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.NotEqual(t, http.StatusUnauthorized, rec.Code, "署名済みの X-Date を無視している")
}

// **`X-Date` を署名する peer の配送が worker 経路でも通ること (#3037 レビュー)。**
//
// `captureSignatureHeaders` が `X-Date` を運ばないと、worker 側の
// `buildSigningString` が `missing required header "x-date"` で落ち、**署名が
// 正しいのに drop される**。handler の同期経路だけを見るテストでは気付けない。
func TestCaptureSignatureHeaders_CarriesXDate(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/inbox", nil)
	req.Header.Set("Signature", "sig")
	req.Header.Set("Date", "d")
	req.Header.Set("X-Date", "x")
	req.Host = "example.com"

	got, _ := captureSignatureHeaders(req)

	assert.Equal(t, "x", got["X-Date"], "署名対象の X-Date が worker へ渡らない")
	assert.Equal(t, "d", got["Date"])
	assert.Equal(t, "example.com", got["Host"])
}

// **署名の headers= に挙がったヘッダーは worker まで運ぶ (#3498)。**
//
// Mastodon はフォロワー限定の投稿の配送に `Collection-Synchronization` を付けて
// 署名する。決め打ちの一覧だけを運ぶと、worker が署名を組み立て直せず
// `missing required header "collection-synchronization"` で捨てていた。
// 受付は通るので、worker と同じ形で組み直して検証するところまで見る。
func TestInbox_AsyncMode_CarriesEverySignedHeader(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq

	body := []byte(`{"type":"Create","actor":"https://remote.example/users/alice","object":{"type":"Note","id":"https://remote.example/notes/1","attributedTo":"https://remote.example/users/alice","to":["https://remote.example/users/alice/followers"],"content":"x"}}`)
	c, rec := newPost(t, body)
	req := c.Request()
	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Collection-Synchronization",
		`collectionId="https://remote.example/users/alice/followers", url="https://remote.example/users/alice/followers_synchronization", digest="abc"`)
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body),
		[]string{"(request-target)", "host", "date", "digest", "content-type", "collection-synchronization"}))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Len(t, enq.calls, 1)
	got := enq.calls[0]
	assert.NotEmpty(t, got.Headers["Collection-Synchronization"], "署名対象の Collection-Synchronization が worker へ渡らない")

	rebuilt, err := http.NewRequest(got.Method, "http://placeholder"+got.Path, bytes.NewReader(got.Body))
	require.NoError(t, err)
	for k, v := range got.Headers {
		rebuilt.Header.Set(k, v)
	}
	require.NoError(t, activitypub.VerifyRequest(rebuilt, pub), "worker と同じ形で組み直した要求の署名が通らない")
}

// 署名の headers= は相手の申告なので、運ぶ数と大きさに上限を付ける (#3498)。
// 疑似ヘッダー ((request-target) など) と、署名に挙がっていないヘッダーは運ばない。
func TestCaptureSignatureHeaders_BoundsExtraHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/inbox", nil)
	req.Host = "example.com"
	names := []string{"(request-target)", "(created)", "date"}
	// 追加のヘッダーの上限 (16) は超え、headers= の名前の数の上限 (32) には収まる数。
	// それを超える一覧は、Signature ヘッダーを読む段で断られる。
	for i := 0; i < 28; i++ {
		name := fmt.Sprintf("x-extra-%02d", i)
		names = append(names, name)
		req.Header.Set(name, "v")
	}
	req.Header.Set("X-Not-Signed", "v")
	req.Header.Set("Date", "d")
	req.Header.Set("Signature", `keyId="https://remote.example/users/alice#main-key",algorithm="rsa-sha256",headers="`+
		strings.Join(names, " ")+`",signature="c2ln"`)

	got, _ := captureSignatureHeaders(req)

	extra := 0
	for k := range got {
		if strings.HasPrefix(k, "X-Extra-") {
			extra++
		}
	}
	assert.Equal(t, maxSignedExtraHeaders, extra, "署名に挙がった追加のヘッダーの数が上限で止まっていない")
	assert.Equal(t, "v", got["X-Extra-00"], "先頭の追加のヘッダーが運ばれていない")
	assert.NotContains(t, got, "X-Not-Signed", "署名に挙がっていないヘッダーまで運んでいる")

	// 大きさの上限: 1 つで上限を超える値は運ばない。
	big := httptest.NewRequest(http.MethodPost, "/inbox", nil)
	big.Header.Set("X-Huge", strings.Repeat("a", maxSignedExtraHeaderBytes+1))
	big.Header.Set("Signature", `keyId="k",headers="date x-huge",signature="c2ln"`)
	gotBig, complete := captureSignatureHeaders(big)
	assert.NotContains(t, gotBig, "X-Huge", "大きさの上限を超える値を運んでいる")
	assert.False(t, complete, "積みきれなかったことを返していない")

	// 上限に収まれば complete。
	small := httptest.NewRequest(http.MethodPost, "/inbox", nil)
	small.Header.Set("X-Small", "v")
	small.Header.Set("Signature", `keyId="k",headers="date x-small",signature="c2ln"`)
	_, complete = captureSignatureHeaders(small)
	assert.True(t, complete)
}

// 署名に挙がったヘッダーを積みきれないときは、受付で 401 にする (#3498)。
// 202 で受けると worker が必ず検証に失敗し、相手には成功に見えたまま捨てる。
func TestInbox_AsyncMode_RejectsSignatureOverHeaderLimits(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	names := []string{"(request-target)", "date", "host", "digest"}
	for i := 0; i <= maxSignedExtraHeaders; i++ {
		name := fmt.Sprintf("x-extra-%02d", i)
		names = append(names, name)
		req.Header.Set(name, "v")
	}
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), names))
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, enq.calls, "積みきれない署名をキューに積んでいる")
}

// 本文のほかに worker へ運ぶもの (送り先と、決め打ちの一覧のヘッダー) は、合計で
// 縛る。上限ちょうどは通し、1 バイトでも超えたら積まない。
func TestCaptureSignatureHeaders_BoundsTheWholeRequest(t *testing.T) {
	const sig = `keyId="k",headers="date",signature="c2ln"`
	build := func(pad func(req *http.Request, n int), n int) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/inbox?q=", nil)
		req.Host = "example.com"
		req.Header.Set("Signature", sig)
		req.Header.Set("Date", "d")
		pad(req, n)
		return req
	}
	// 署名の引用符は、JSON では 1 つにつき 1 バイト増える。
	base := len("/inbox?q=") + len("example.com") + len(sig) + strings.Count(sig, `"`) + len("d")
	room := maxCapturedRequestBytes - base

	header := func(name string) func(*http.Request, int) {
		return func(req *http.Request, n int) { req.Header.Set(name, strings.Repeat("a", n)) }
	}
	for name, pad := range map[string]func(*http.Request, int){
		"Digest":         header("Digest"),
		"Content-Type":   header("Content-Type"),
		"Content-Length": header("Content-Length"),
		"X-Date":         header("X-Date"),
		"Accept":         header("Accept"),
		"Host":           func(req *http.Request, n int) { req.Host += strings.Repeat("a", n) },
		"query":          func(req *http.Request, n int) { req.URL.RawQuery += strings.Repeat("a", n) },
		"escaped path": func(req *http.Request, n int) {
			req.URL.Path = "/inbox/" + strings.Repeat(" ", (n-1)/3)
			req.URL.RawQuery += strings.Repeat("a", (n-1)%3)
		},
		"several": func(req *http.Request, n int) {
			req.Header.Set("Accept", strings.Repeat("a", n/2))
			req.Header.Set("Digest", strings.Repeat("a", n-n/2))
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, complete := captureSignatureHeaders(build(pad, room))
			assert.True(t, complete, "上限ちょうどを断っている")
			assert.Equal(t, "d", got["Date"])

			got, complete = captureSignatureHeaders(build(pad, room+1))
			assert.False(t, complete, "上限を超えても積んでいる")
			assert.Empty(t, got)
		})
	}
}

// 上限を超えた要求は、正しく署名されていても受付で 401 にし、キューに積まない。
func TestInbox_AsyncMode_RejectsAnOversizedRequest(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	for name, tc := range map[string]struct {
		pad  func(req *http.Request)
		want int
	}{
		"plain":        {func(*http.Request) {}, http.StatusAccepted},
		"large header": {func(req *http.Request) { req.Header.Set("Accept", strings.Repeat("a", maxCapturedRequestBytes)) }, http.StatusUnauthorized},
		"long query":   {func(req *http.Request) { req.URL.RawQuery = strings.Repeat("a", maxCapturedRequestBytes) }, http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newHandler(t, pub)
			enq := &recordingEnqueuer{}
			h.enqueuer = enq
			c, rec := newPost(t, body)
			req := c.Request()
			tc.pad(req)
			require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body),
				[]string{"(request-target)", "date", "host", "digest"}))
			req.Host = "example.com"

			require.NoError(t, h.Inbox(c))
			assert.Equal(t, tc.want, rec.Code)
			if tc.want == http.StatusAccepted {
				assert.Len(t, enq.calls, 1)
			} else {
				assert.Empty(t, enq.calls, "上限を超えた要求をキューに積んでいる")
			}
		})
	}
}

// キューに積む大きさは、JSON のエスケープの後の長さで数える。
func TestCaptureSignatureHeaders_CountsTheEscapedSize(t *testing.T) {
	capture := func(change func(*http.Request)) bool {
		req := httptest.NewRequest(http.MethodPost, "/inbox", nil)
		req.Header.Set("Signature", `keyId="k",headers="date x-extra",signature="c2ln"`)
		req.Header.Set("Date", "d")
		change(req)
		_, complete := captureSignatureHeaders(req)
		return complete
	}
	for name, tt := range map[string]struct {
		unit string
		size int
	}{"ampersand": {"&", 6}, "quote": {`"`, 2}, "plain": {"a", 1}} {
		t.Run(name, func(t *testing.T) {
			for _, over := range []bool{false, true} {
				// 決め打ちのほかの値の分として 1KiB を空ける。
				n := (maxCapturedRequestBytes - 1<<10) / tt.size
				if over {
					n = maxCapturedRequestBytes/tt.size + 1
				}
				value := strings.Repeat(tt.unit, n)
				assert.Equal(t, !over, capture(func(r *http.Request) { r.Header.Set("Accept", value) }), "header")
				if tt.unit != `"` {
					assert.Equal(t, !over, capture(func(r *http.Request) { r.URL.RawQuery = value }), "query")
				}
				m := maxSignedExtraHeaderBytes / tt.size
				if over {
					m++
				}
				assert.Equal(t, !over, capture(func(r *http.Request) { r.Header.Set("X-Extra", strings.Repeat(tt.unit, m)) }), "extra header")
			}
		})
	}
}

// 上限の値そのものを確かめる。長い keyId と RSA-4096 の署名と長い送り先でも、普通の配送は通る。
func TestCaptureSignatureHeaders_AcceptsALargeLegitimateDelivery(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/users/"+strings.Repeat("a", 500)+"/inbox?"+strings.Repeat("b=1&", 100), nil)
	req.Header.Set("Signature", `keyId="https://remote.example/users/`+strings.Repeat("k", 2000)+`#main-key",headers="(request-target) host date digest",signature="`+strings.Repeat("A", 684)+`"`)
	req.Header.Set("Date", "Mon, 28 Dec 2026 00:00:00 GMT")
	req.Header.Set("Digest", "SHA-256="+strings.Repeat("A", 44))
	req.Header.Set("Accept", strings.Repeat("application/activity+json, ", 40))
	_, complete := captureSignatureHeaders(req)
	assert.True(t, complete)
	assert.Equal(t, 32<<10, maxCapturedRequestBytes)
}
