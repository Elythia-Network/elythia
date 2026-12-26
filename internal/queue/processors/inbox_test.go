package processors_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/deliveryhealth"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubFedProcessor は processors.FederationProcessor を満たす最小スタブ。
// federation.NewProcessor の重い依存 chain (resolver / userRepo / noteRepo)
// を組まずに InboxProcessor の dispatch 経路を unit-test するため切る。
type stubFedProcessor struct {
	calls    [][]byte
	returnFn func(body []byte) error
}

func (s *stubFedProcessor) Process(body []byte) error {
	s.calls = append(s.calls, body)
	if s.returnFn != nil {
		return s.returnFn(body)
	}
	return nil
}

func mustEncode(t testing.TB, p queue.InboxPayload) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	require.NoError(t, err)
	return b
}

// #534: InboxProcessor は payload decode 失敗を ErrSkipRetry で確定 fail に
// する (壊れた payload を retry しても無限ループするため)。
func TestInboxProcessor_DecodeFailureIsSkipRetry(t *testing.T) {
	p := processors.NewInboxProcessor(&stubFedProcessor{}, nil, nil, nil, nil, nil)

	err := p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     []byte(`{not json`),
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, driver.ErrSkipRetry),
		"malformed payload should bubble up driver.ErrSkipRetry to suppress retries")
}

// 正常 path: federation.Processor.Process が nil を返せば Handle も nil。
func TestInboxProcessor_HappyPathDelegatesToFederation(t *testing.T) {
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)

	body := []byte(`{"type":"Follow","actor":"https://e/u/a"}`)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, queue.InboxPayload{Body: body, Host: "e"}),
	}))
	require.Len(t, stub.calls, 1)
	assert.JSONEq(t, string(body), string(stub.calls[0]))
}

// ErrUnsupportedActivity は HTTP 同期処理時と同じく成功扱い。worker が
// 永続 retry に持ち込まないようにするため。
func TestInboxProcessor_UnsupportedActivityIsSwallowed(t *testing.T) {
	stub := &stubFedProcessor{returnFn: func(_ []byte) error {
		return federation.ErrUnsupportedActivity
	}}
	p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)

	err := p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, queue.InboxPayload{Body: []byte(`{}`)}),
	})
	assert.NoError(t, err, "unsupported type should not fail the worker")
}

func TestInboxProcessor_InboundLocalReferencePolicyDropsButLookupFailuresRetry(t *testing.T) {
	newTask := func(t *testing.T) driver.RawTask {
		t.Helper()
		return driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, queue.InboxPayload{Body: []byte(`{}`)})}
	}

	policyStub := &stubFedProcessor{returnFn: func(_ []byte) error {
		return federation.ErrInboundLocalReferenceUnavailable
	}}
	err := processors.NewInboxProcessor(policyStub, nil, nil, nil, nil, nil).Handle(context.Background(), newTask(t))
	require.NoError(t, err, "permanent local-reference policy refusals should be acknowledged")

	lookupErr := fmt.Errorf("%w: database unavailable", federation.ErrInboundLocalReferenceFailure)
	transientStub := &stubFedProcessor{returnFn: func(_ []byte) error { return lookupErr }}
	err = processors.NewInboxProcessor(transientStub, nil, nil, nil, nil, nil).Handle(context.Background(), newTask(t))
	require.ErrorIs(t, err, federation.ErrInboundLocalReferenceFailure)
	assert.False(t, errors.Is(err, driver.ErrSkipRetry), "lookup failures must remain retryable")
}

// stubVerifier returns the supplied actor + pubkey deterministically so
// worker-side signature verification can be exercised without the full
// federation.Resolver dep chain.
type stubVerifier struct {
	actor  *model.User
	pubKey string
	// refetchedKey, when set, replaces pubKey on RefetchPublicKey, as if the
	// actor had rotated its key (#4437). refetches counts the calls.
	refetchedKey string
	refetches    int
	refetchedURI string
	// refetchErr fails RefetchPublicKey.
	refetchErr error
}

func (s *stubVerifier) RefetchPublicKey(_, actorURI string) (bool, error) {
	s.refetches++
	s.refetchedURI = actorURI
	if s.refetchErr != nil {
		return false, s.refetchErr
	}
	if s.refetchedKey == "" {
		return false, nil
	}
	s.pubKey = s.refetchedKey
	return true, nil
}

func (s *stubVerifier) ResolveSigner(_ string) (*model.User, error) {
	if s.actor == nil {
		return nil, errors.New("not found")
	}
	return s.actor, nil
}

func (s *stubVerifier) PublicKeyForActor(_ string) (string, error) {
	if s.pubKey == "" {
		return "", errors.New("no key")
	}
	return s.pubKey, nil
}

// PublicKeyForKeyID は dual lookup を mock では行わず、常に primary key を
// 返す。Ed25519 / keyId fragment 別 dispatch のテストは federation.Resolver
// 側の integration test で cover する。
func (s *stubVerifier) PublicKeyForKeyID(actorID, _ string) (string, error) {
	return s.PublicKeyForActor(actorID)
}

type stubBlocker struct{ blocked, allowed func(string) bool }

func (s *stubBlocker) IsBlocked(h string) bool {
	if s.blocked == nil {
		return false
	}
	return s.blocked(h)
}

func (s *stubBlocker) IsAllowed(h string) bool {
	if s.allowed == nil {
		return true
	}
	return s.allowed(h)
}

type stubInstanceTracker struct{ hosts []string }

func (s *stubInstanceTracker) MarkRequestReceived(host string) error {
	s.hosts = append(s.hosts, host)
	return nil
}

type stubInboxChartHook struct{ hosts []string }

func (s *stubInboxChartHook) OnInboxReceived(host string) {
	s.hosts = append(s.hosts, host)
}

// signed builds a payload whose Headers/Method/Path can be re-verified
// against the supplied private key. Mirrors what the new handler emits.
func signedInboxPayload(t testing.TB, key *activitypub.PrivateKey, body []byte) queue.InboxPayload {
	t.Helper()
	return signedInboxPayloadAt(t, key, body, "https://example.com/inbox")
}

// signedInboxPayloadAt is signedInboxPayload for an arbitrary inbox URL. Path
// carries the RequestURI (path + query) exactly as the async inbox handler does.
func signedInboxPayloadAt(t testing.TB, key *activitypub.PrivateKey, body []byte, target string) queue.InboxPayload {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, nil)
	req.Host = "example.com"
	digest := activitypub.SHA256Digest(body)
	require.NoError(t, activitypub.SignRequest(req, key, digest, []string{"(request-target)", "date", "host", "digest"}))
	headers := map[string]string{}
	for _, h := range []string{"Signature", "Date", "Host", "Digest"} {
		if v := req.Header.Get(h); v != "" {
			headers[h] = v
		}
	}
	if headers["Host"] == "" && req.Host != "" {
		headers["Host"] = req.Host
	}
	return queue.InboxPayload{
		Body:    body,
		Method:  req.Method,
		Path:    req.URL.RequestURI(),
		Headers: headers,
	}
}

// 本家 7c9c38c04a: 送信側は `(request-target)` を path + query で署名する。
// query 付きの inbox 宛てに署名された activity も、worker 側で組み直した
// request で検証が通ること (空の `?` も含む)。
func TestInboxProcessor_VerifiesSignatureWithQuery(t *testing.T) {
	for _, target := range []string{"https://example.com/inbox?x=1", "https://example.com/inbox?"} {
		t.Run(target, func(t *testing.T) {
			priv, pub, err := activitypub.GenerateRSAKeypair()
			require.NoError(t, err)
			key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
			require.NoError(t, err)

			host := "remote.example"
			aliceURI := "https://remote.example/users/alice"
			verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

			body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
			payload := signedInboxPayloadAt(t, key, body, target)
			require.Contains(t, payload.Path, "?")

			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, payload),
			}))
			require.Len(t, stub.calls, 1, "signature over path+query must verify in the worker")
		})
	}
}

// #565: payload に Headers が含まれている場合、worker は signature を
// 再 verify し、成功時に instance tracker / chart hook を呼ぶ。
func TestInboxProcessor_VerifiesSignatureAndCommitsHooks(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &stubVerifier{
		actor:  &model.User{ID: "alice", Host: &host, URI: &aliceURI},
		pubKey: pub,
	}
	tracker := &stubInstanceTracker{}
	chart := &stubInboxChartHook{}

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	p.SetInstanceTracker(tracker)
	p.SetChartHook(chart)

	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
	payload := signedInboxPayload(t, key, body)

	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	require.Len(t, stub.calls, 1, "Process should run after verify")
	assert.Equal(t, []string{host}, tracker.hosts)
	assert.Equal(t, []string{host}, chart.hosts)
}

// #1779: activity.id の host が actor の host と一致しなければ drop される
// (foreign-host id spoofing 対策、upstream signerHost!==activity.id host gate)。
func TestInboxProcessor_RejectsForeignActivityIDHost(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	// activity.id が foreign host (evil.example) → drop。
	body := []byte(`{"id":"https://evil.example/announces/1","type":"Announce","actor":"https://remote.example/users/alice"}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls, "foreign-host activity.id must be dropped before Process")
}

// #1779: activity.id が欠落 (string でない) なら drop される。
func TestInboxProcessor_RejectsMissingActivityID(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice"}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls, "activity without a string id must be dropped")
}

// host が blockedHosts に入っていれば verify 後に Process まで到達せず
// silently drop される (sender に retry 要求しない)。
func TestInboxProcessor_BlockedHostDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	verifier := &stubVerifier{
		actor:  &model.User{ID: "alice", Host: &host},
		pubKey: pub,
	}
	blocker := &stubBlocker{blocked: func(h string) bool { return h == host }}

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, blocker, nil, nil, nil)

	body := []byte(`{"type":"Follow"}`)
	payload := signedInboxPayload(t, key, body)

	err = p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	})
	assert.NoError(t, err, "blocked host should not bubble up an error")
	assert.Empty(t, stub.calls, "Process must NOT run for blocked host")
}

// signature 検証失敗 (例: pubkey 不一致) は drop で扱う。retry しても
// 成功しない静的 error なので driver retry を抑止する。
func TestInboxProcessor_VerifyFailureDropped(t *testing.T) {
	priv, _, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	// 別 keypair の pub を持たせる → verify が失敗する
	_, otherPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)

	host := "remote.example"
	verifier := &stubVerifier{
		actor:  &model.User{ID: "alice", Host: &host},
		pubKey: otherPub,
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	payload := signedInboxPayload(t, key, []byte(`{"type":"Follow"}`))
	err = p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	})
	assert.NoError(t, err, "verify failures are dropped silently, not retried")
	assert.Empty(t, stub.calls)
}

// hostBlocker が "allowed=false" を返した場合も blocked 経路と同じく
// silently drop されること (IsBlocked=false でも IsAllowed=false なら
// federation policy 上 reject)。
func TestInboxProcessor_DisallowedHostDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host}, pubKey: pub}
	blocker := &stubBlocker{
		blocked: func(string) bool { return false },
		allowed: func(string) bool { return false },
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, blocker, nil, nil, nil)

	payload := signedInboxPayload(t, key, []byte(`{}`))
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls)
}

// host が nil な actor (= local) は blocked / tracker / chart 全て
// no-op で素通りし Process まで到達する。
func TestInboxProcessor_LocalActorSkipsHostDependentHooks(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	localURI := "https://example.com/users/alice"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: nil, URI: &localURI}, pubKey: pub}
	tracker := &stubInstanceTracker{}
	chart := &stubInboxChartHook{}
	blocker := &stubBlocker{}

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, blocker, nil, nil, nil)
	p.SetInstanceTracker(tracker)
	p.SetChartHook(chart)

	payload := signedInboxPayload(t, key, []byte(`{"id":"https://example.com/follows/1","type":"Follow","actor":"https://example.com/users/alice"}`))
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	require.Len(t, stub.calls, 1)
	assert.Empty(t, tracker.hosts, "local actor must not trigger instance tracker")
	assert.Empty(t, chart.hosts, "local actor must not trigger chart hook")
}

// signature header が壊れていれば parse 段階で失敗 → drop。
func TestInboxProcessor_InvalidSignatureHeaderDropped(t *testing.T) {
	verifier := &stubVerifier{actor: &model.User{ID: "alice"}, pubKey: "x"}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	payload := queue.InboxPayload{
		Body:    []byte(`{}`),
		Method:  "POST",
		Path:    "/inbox",
		Headers: map[string]string{"Signature": "not-a-valid-sig", "Host": "x", "Date": "today"},
	}
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls)
}

// resolver が actor を見つけられない (= ResolveActor error) と verify は
// drop される (404 sender に伝えても解決しないため retry しない)。
func TestInboxProcessor_ResolveActorErrorDropped(t *testing.T) {
	priv, _, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	verifier := &stubVerifier{actor: nil, pubKey: ""}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	payload := signedInboxPayload(t, key, []byte(`{}`))
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls)
}

// Headers が空の payload (= legacy 形式 / 同期 handler 経路) では verify
// は skip され、Process が直接走る。後方互換のため。
func TestInboxProcessor_LegacyPayloadSkipsVerify(t *testing.T) {
	verifier := &stubVerifier{} // never called
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body: mustEncode(t, queue.InboxPayload{
			Body: []byte(`{"type":"Follow"}`),
			Host: "legacy.example",
		}),
	}))
	require.Len(t, stub.calls, 1, "legacy payload still reaches Process")
}

// --- LD-Signature gate (#1164 Phase D) ---

// stubLDVerifier captures LD-Signature verifier calls and lets tests force
// the outcome.
type stubLDVerifier struct {
	err error
	// VerifyAndCompact outcome (forwarded-activity and legacy paths).
	creator string
	// keyUserID is the owner of the key the stub claims to have verified with.
	keyUserID    string
	present      bool
	creatorCount int
	// compactedBody overrides the Body VerifyAndCompact returns.
	compactedBody []byte
	// CheckForbiddenDirectivesInSource outcome (signer==actor path, #2106 N26).
	forbiddenErr   error
	forbiddenCount int
	// forbiddenSources records the Source of each checked activity.
	forbiddenSources [][]byte
}

func (s *stubLDVerifier) CheckForbiddenDirectivesInSource(activity federation.NormalizedActivity) error {
	s.forbiddenCount++
	s.forbiddenSources = append(s.forbiddenSources, activity.Source())
	return s.forbiddenErr
}

// VerifyAndCompact は compact の代わりに入力をそのまま Body として返す
// (compactedBody を指定したときはそれを返す)。
func (s *stubLDVerifier) VerifyAndCompact(body []byte) (federation.VerifiedLDActivity, bool, error) {
	s.creatorCount++
	if s.err != nil {
		return federation.VerifiedLDActivity{}, s.present, s.err
	}
	out := body
	if s.compactedBody != nil {
		out = s.compactedBody
	}
	return federation.VerifiedLDActivity{Creator: s.creator, KeyUserID: s.keyUserID, Body: out}, s.present, nil
}

// multiActorVerifier resolves different actors keyed by the (fragment-less)
// actor URI passed to ResolveSigner, so actor-authorization tests can model a
// signer and an LD-Signature creator that map to distinct users.
type multiActorVerifier struct {
	pubKey string
	// refetches counts RefetchPublicKey calls (#4437).
	refetches int
	byURI     map[string]*model.User
	// errByURI injects a per-URI lookup failure (#3121)。「解決できない」と
	// 「引けなかった」を分けて試すために使う。
	errByURI map[string]error
}

func (m *multiActorVerifier) RefetchPublicKey(_, _ string) (bool, error) {
	m.refetches++
	return false, nil
}

func (m *multiActorVerifier) ResolveSigner(actorURI string) (*model.User, error) {
	if err, ok := m.errByURI[actorURI]; ok {
		return nil, err
	}
	if u, ok := m.byURI[actorURI]; ok {
		return u, nil
	}
	return nil, errors.New("not found")
}

func (m *multiActorVerifier) PublicKeyForActor(_ string) (string, error) {
	return m.pubKey, nil
}

func (m *multiActorVerifier) PublicKeyForKeyID(_, _ string) (string, error) {
	return m.pubKey, nil
}

func uptr(s string) *string { return &s }

// 署名者 (HTTP signature) と activity body の actor が異なり、LD-Signature も
// 無い場合は actor spoofing として drop される。
func TestInboxProcessor_ActorSpoofDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	// 署名者 = evil/bob だが body actor は victim/alice を詐称する。
	key, err := activitypub.NewPrivateKey("https://evil.example/users/bob#main-key", priv)
	require.NoError(t, err)

	bobHost := "evil.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://evil.example/users/bob": {ID: "bob", Host: &bobHost, URI: uptr("https://evil.example/users/bob")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	p.SetLDSignatureVerifier(&stubLDVerifier{present: false})

	body := []byte(`{"type":"Delete","actor":"https://victim.example/users/alice","object":"https://victim.example/notes/1"}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls, "spoofed actor (signer != actor, no LD-sig) must be dropped")
}

// 署名者 != actor でも、LD-Signature が body actor を正しく認証していれば
// 転送活動として受理する (Mastodon-style forwarding)。
func TestInboxProcessor_ForwardedWithValidLDSig(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	// 署名者 = relay。
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	originHost := "origin.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor":        {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
			"https://origin.example/users/alice": {ID: "alice", Host: &originHost, URI: uptr("https://origin.example/users/alice")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	// LD-Signature が origin/alice の鍵で署名済 (creator が alice を指す)。
	p.SetLDSignatureVerifier(&stubLDVerifier{present: true, creator: "https://origin.example/users/alice#main-key", keyUserID: "alice"})

	body := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://origin.example/users/alice#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	require.Len(t, stub.calls, 1, "forwarded activity authenticated by LD-Signature must be processed")
}

// activity.actor が embedded object ({"id": ...}) 形式でも署名者 URI と
// 照合できる (upstream #17340 互換)。
func TestInboxProcessor_ActorObjectFormMatches(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://remote.example/users/alice": {ID: "alice", Host: &host, URI: uptr("https://remote.example/users/alice")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	// `id` を持たせる。upstream も `typeof activity.id !== 'string'` で
	// drop するので、無いと actor 形式に関係なく落ちてゲートを通らない。
	body := []byte(`{"id":"https://remote.example/activities/1","type":"Follow","actor":{"id":"https://remote.example/users/alice","type":"Person"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	require.Len(t, stub.calls, 1, "object-form actor matching the signer must be processed")
}

// 署名者 != actor かつ LD verifier 未配線なら drop。
func TestInboxProcessor_ActorMismatchNoLDVerifierDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://evil.example/users/bob#main-key", priv)
	require.NoError(t, err)

	bobHost := "evil.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://evil.example/users/bob": {ID: "bob", Host: &bobHost, URI: uptr("https://evil.example/users/bob")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	body := []byte(`{"type":"Delete","actor":"https://victim.example/users/alice"}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls, "mismatch with no LD verifier must be dropped")
}

// 署名者 != actor、LD-Signature は present だが creator を resolve できない
// 場合は drop。
func TestInboxProcessor_ForwardedLDCreatorUnresolvableDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor": {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
			// LD creator (unknown.example) は byURI に無い → ResolveActor が error。
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	p.SetLDSignatureVerifier(&stubLDVerifier{present: true})

	body := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://unknown.example/users/x#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls, "unresolvable LD creator must be dropped")
}

// 署名者 != actor で LD-Signature はあるが、その creator が body actor とは
// 別人を指す場合は drop する (自分の鍵で署名して他人を詐称する攻撃)。
func TestInboxProcessor_ForwardedLDSigWrongActorDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	evilHost := "evil.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor":    {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
			"https://evil.example/users/mal": {ID: "mal", Host: &evilHost, URI: uptr("https://evil.example/users/mal")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	// LD creator = mal だが body actor は alice を詐称。
	p.SetLDSignatureVerifier(&stubLDVerifier{present: true, creator: "https://evil.example/users/mal#main-key", keyUserID: "mal"})

	body := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://evil.example/users/mal#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Empty(t, stub.calls, "LD-Signature creator != activity.actor must be dropped")
}

// AUTH-1 regression guard: gate は Process と同じ正規化 (unwrap + JSON-LD
// Normalize) を経た actor で判定するため、`as:actor` / `actor:{"@id":...}` /
// singleton-array wrap のいずれの形状でも署名者と異なる actor を詐称した
// 活動は drop される (raw body を直 parse していた頃はこれらで gate を
// すり抜けられた)。
func TestInboxProcessor_SpoofShapesDropped(t *testing.T) {
	bobHost := "evil.example"
	newP := func(t *testing.T) (*processors.InboxProcessor, *stubFedProcessor, *activitypub.PrivateKey) {
		t.Helper()
		priv, pub, err := activitypub.GenerateRSAKeypair()
		require.NoError(t, err)
		key, err := activitypub.NewPrivateKey("https://evil.example/users/bob#main-key", priv)
		require.NoError(t, err)
		verifier := &multiActorVerifier{
			pubKey: pub,
			byURI: map[string]*model.User{
				"https://evil.example/users/bob": {ID: "bob", Host: &bobHost, URI: uptr("https://evil.example/users/bob")},
			},
		}
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
		p.SetLDSignatureVerifier(&stubLDVerifier{present: false})
		return p, stub, key
	}

	// id は actor と同じホストにする。無いと、署名者との照合より先に落ちる。
	cases := map[string]string{
		"as:actor prefix": `{"id":"https://victim.example/activities/1","type":"Delete","as:actor":"https://victim.example/users/alice","object":"https://victim.example/notes/1"}`,
		"@id object form": `{"id":"https://victim.example/activities/1","type":"Delete","actor":{"@id":"https://victim.example/users/alice"},"object":"https://victim.example/notes/1"}`,
		"singleton array": `[{"id":"https://victim.example/activities/1","type":"Delete","actor":"https://victim.example/users/alice","object":"https://victim.example/notes/1"}]`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			p, stub, key := newP(t)
			payload := signedInboxPayload(t, key, []byte(body))
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, payload),
			}))
			assert.Empty(t, stub.calls, "spoofed actor via %s must be dropped", name)
		})
	}
}

// SetLDSignatureVerifier 未配線 (= ldVerifier nil) なら gate は skip され
// federation.Processor.Process が呼ばれる。
func TestInboxProcessor_LDVerify_NoVerifierBypassesGate(t *testing.T) {
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, queue.InboxPayload{Body: []byte(`{"type":"Note"}`)}),
	}))
	require.Len(t, stub.calls, 1)
}

// LD-Sig verify pass (= VerifyAndCompact nil error) なら Process が呼ばれる。
func TestInboxProcessor_LDVerify_PassDelegates(t *testing.T) {
	stub := &stubFedProcessor{}
	verifier := &stubLDVerifier{err: nil}
	p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)
	p.SetLDSignatureVerifier(verifier)

	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, queue.InboxPayload{Body: []byte(`{"type":"Note"}`)}),
	}))
	assert.Equal(t, 1, verifier.creatorCount, "VerifyAndCompact is called exactly once")
	require.Len(t, stub.calls, 1, "verify pass → Process is called")
}

// LD-Sig verify fail (= VerifyAndCompact returns error) なら Process は呼ばれず
// activity が drop される (= queue ack するが Process bypass)。
func TestInboxProcessor_LDVerify_FailDropsActivity(t *testing.T) {
	stub := &stubFedProcessor{}
	verifier := &stubLDVerifier{err: errors.New("bad signature")}
	p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)
	p.SetLDSignatureVerifier(verifier)

	err := p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, queue.InboxPayload{Body: []byte(`{"type":"Note"}`)}),
	})
	require.NoError(t, err, "verify fail でも error は返さず ack (= 同 activity を retry に乗せない)")
	assert.Equal(t, 1, verifier.creatorCount)
	require.Len(t, stub.calls, 0, "verify fail → Process is NOT called (activity dropped)")
}

// Headers の無い legacy 経路でも、LD-Signature を検証したなら**署名が覆う内容**
// (compact 済みの文書) を渡す。生 body には署名外のキーを誰でも足せる。
func TestInboxProcessor_LDVerify_LegacyPathDispatchesCompactedBody(t *testing.T) {
	raw := []byte(`{"type":"Note","_misskey_content":"FORGED","signature":{"type":"RsaSignature2017"}}`)
	compacted := []byte(`{"type":"Note","content":"signed"}`)
	tests := []struct {
		name    string
		present bool
		want    []byte
	}{
		{name: "signature present dispatches compacted body", present: true, want: compacted},
		{name: "no signature dispatches raw body", present: false, want: raw},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)
			p.SetLDSignatureVerifier(&stubLDVerifier{present: tc.present, compactedBody: compacted})
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, queue.InboxPayload{Body: raw}),
			}))
			require.Len(t, stub.calls, 1)
			assert.JSONEq(t, string(tc.want), string(stub.calls[0]))
		})
	}
}

// 任意 error は driver の retry policy (inboxJobMaxAttempts) に任せるため
// そのまま返す (ErrSkipRetry を付けない)。
func TestInboxProcessor_GenericErrorPropagatesForRetry(t *testing.T) {
	boom := errors.New("transient db error")
	stub := &stubFedProcessor{returnFn: func(_ []byte) error { return boom }}
	p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)

	err := p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, queue.InboxPayload{Body: []byte(`{}`)}),
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, boom), "underlying error must be wrapped, not swallowed")
	assert.False(t, errors.Is(err, driver.ErrSkipRetry),
		"transient errors should NOT carry ErrSkipRetry — driver retry handles them")
}

// #2106 N26: HTTP 署名済 + signer==actor の通常経路では、LD-Signature verify 失敗
// (creator 鍵未解決 / legacy LD-sig 等) でも正規 activity を drop しない (upstream は
// LD-Signature を一切検証しない)。forbidden-directive hardening は維持する。
func TestInboxProcessor_SignerIsActor_LDSigVerifyFailureNotDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://remote.example/users/alice": {ID: "alice", Host: &host, URI: uptr("https://remote.example/users/alice")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	// VerifyAndCompact はエラー (鍵未解決) だが forbidden-directive check は通る。
	ldv := &stubLDVerifier{present: true, err: errors.New("ld-sig: public key not found"), forbiddenErr: nil}
	p.SetLDSignatureVerifier(ldv)

	body := []byte(`{"id":"https://remote.example/creates/1","type":"Create","actor":"https://remote.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://remote.example/users/alice#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload),
	}))
	require.Len(t, stub.calls, 1, "signer==actor の HTTP 署名済 activity は LD-sig verify 失敗でも処理される")
	assert.Equal(t, 0, ldv.creatorCount, "signer==actor 経路では VerifyAndCompact を呼ばない")
	assert.Equal(t, 1, ldv.forbiddenCount, "forbidden-directive hardening は実行する")
}

// #2106 N26: signer==actor でも forbidden directive が検出されれば drop する (hardening 維持)。
func TestInboxProcessor_SignerIsActor_ForbiddenDirectiveDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://remote.example/users/alice": {ID: "alice", Host: &host, URI: uptr("https://remote.example/users/alice")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	ldv := &stubLDVerifier{present: true, forbiddenErr: errors.New("ld-sig: forbidden directive")}
	p.SetLDSignatureVerifier(ldv)

	body := []byte(`{"id":"https://remote.example/creates/1","type":"Create","actor":"https://remote.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://remote.example/users/alice#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload),
	}))
	require.Len(t, stub.calls, 0, "forbidden directive は signer==actor でも drop する")
	assert.Equal(t, 1, ldv.forbiddenCount)
}

// memReplayGuard is an in-memory InboxReplayGuard for tests.
type memReplayGuard struct {
	seen map[string]bool
	// claims are the processing marks, by key, holding their owner.
	claims map[string]string
	err    error
}

func newMemReplayGuard() *memReplayGuard {
	return &memReplayGuard{seen: map[string]bool{}, claims: map[string]string{}}
}

func (g *memReplayGuard) Claim(_ context.Context, id, owner string) (bool, error) {
	if g.err != nil {
		return false, g.err
	}
	if g.seen[id] {
		return false, nil
	}
	if held, ok := g.claims[id]; ok {
		return held == owner, nil
	}
	g.claims[id] = owner
	return true, nil
}

func (g *memReplayGuard) Remember(_ context.Context, id string) error {
	if g.err != nil {
		return g.err
	}
	g.seen[id] = true
	delete(g.claims, id)
	return nil
}

func (g *memReplayGuard) Release(_ context.Context, id, owner string) error {
	if g.err != nil {
		return g.err
	}
	if g.claims[id] == owner {
		delete(g.claims, id)
	}
	return nil
}

// signedReplayFixture builds a verifier + signed payload for one remote actor.
// 既存の signedInboxFixture (telemetry test 側) は actor に URI を持たせないので、
// authorizeActor を通る形の別ヘルパにしてある。
func signedReplayFixture(t *testing.T, body []byte) (*stubVerifier, queue.InboxPayload) {
	t.Helper()
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	v := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}
	return v, signedInboxPayload(t, key, body)
}

// 同じ activity を 2 度投げたら 2 度目は処理されないこと。
//
// **署名の Date に窓を入れても、窓の内側はまだ投げ直せる。** ハンドラは冪等
// なので単発の再送は無害だが、Undo(Follow) のような「状態を戻す」活動を後から
// 差し込まれると連合の状態が巻き戻る。
func TestInboxProcessor_DropsReplayedActivity(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, newMemReplayGuard())

	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
	require.NoError(t, p.Handle(context.Background(), task))
	require.Len(t, stub.calls, 1)

	// 同じ payload をそのまま投げ直す (= 捕まえた署名付きリクエストの再投函)。
	require.NoError(t, p.Handle(context.Background(), task))
	assert.Len(t, stub.calls, 1, "再投函が処理されている")
}

// **処理中の再投函も捨てる。** 見てから処理して覚える順だと、最初の処理が終わる
// 前に投げ直した同じリクエストも「まだ見ていない」と判断して通っていた。
func TestInboxProcessor_DropsReplayWhileTheFirstIsProcessing(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/c","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)
	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}

	var p *processors.InboxProcessor
	var nestedErr error
	nested := false
	stub := &stubFedProcessor{returnFn: func([]byte) error {
		if !nested {
			nested = true
			// 最初の処理の途中で、別のジョブとして同じリクエストが届く。
			nestedErr = p.Handle(driver.WithJobID(context.Background(), "2"), task)
		}
		return nil
	}}
	guard := newMemReplayGuard()
	p = processors.NewInboxProcessor(stub, verifier, nil, nil, nil, guard)
	require.NoError(t, p.Handle(driver.WithJobID(context.Background(), "1"), task))
	require.NoError(t, nestedErr)
	assert.Len(t, stub.calls, 1, "the replay sent while the first was processing went through")
	assert.Empty(t, guard.claims, "the processing marks became processed records")
}

// **同じジョブの再試行は、自分の印を通れる。** ワーカーが処理の途中で落ちると印が
// 残るが、取り直した同じジョブまで再投函として捨てると、活動が失われる。
func TestInboxProcessor_RetryOfTheSameJobPassesItsMark(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/r","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)
	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
	stub := &stubFedProcessor{}
	guard := newMemReplayGuard()
	// 落ちたジョブ 7 が残した印。
	guard.claims[digestReplayKeyOf(payload.Headers["Date"], payload.Headers["Digest"])] = "job:7"
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, guard)

	require.NoError(t, p.Handle(driver.WithJobID(context.Background(), "8"), task))
	assert.Empty(t, stub.calls, "another job is a replay")
	require.NoError(t, p.Handle(driver.WithJobID(context.Background(), "7"), task))
	assert.Len(t, stub.calls, 1, "the same job's retry is processed")
}

// **処理が失敗したら、印を外す。** 外さないと、印の期限まで同じリクエストを処理し
// 直せない。
func TestInboxProcessor_FailureReleasesTheMark(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/f","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)
	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
	stub := &stubFedProcessor{returnFn: func([]byte) error { return errors.New("transient") }}
	guard := newMemReplayGuard()
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, guard)

	require.Error(t, p.Handle(driver.WithJobID(context.Background(), "1"), task))
	assert.Empty(t, guard.claims)
	assert.Empty(t, guard.seen)
}

// **処理が失敗したら覚えない。** 先に覚えると、キューの再試行を自分で
// 再投函として捨ててしまい、activity が永久に失われる。
func TestInboxProcessor_RetryAfterFailureIsNotDropped(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/2","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)

	failing := true
	stub := &stubFedProcessor{returnFn: func([]byte) error {
		if failing {
			return errors.New("transient")
		}
		return nil
	}}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, newMemReplayGuard())

	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
	require.Error(t, p.Handle(context.Background(), task))
	require.Len(t, stub.calls, 1)

	// 再試行は通ること。
	failing = false
	require.NoError(t, p.Handle(context.Background(), task))
	assert.Len(t, stub.calls, 2, "再試行が再投函として捨てられている")
}

// guard が壊れていても受信は止めない (fail-open)。**Redis の不調で連合の受信が
// 止まるほうが、再投函を通すより害が大きい。**
func TestInboxProcessor_ReplayGuardFailureIsFailOpen(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/3","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)

	guard := newMemReplayGuard()
	guard.err = errors.New("redis down")

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, guard)

	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
	require.NoError(t, p.Handle(context.Background(), task))
	assert.Len(t, stub.calls, 1, "guard 障害で受信が止まっている")
}

// guard 未配線でも従来どおり動くこと。
func TestInboxProcessor_WorksWithoutReplayGuard(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/4","type":"Follow","actor":"https://remote.example/users/alice"}`)
	verifier, payload := signedReplayFixture(t, body)

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)

	task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
	require.NoError(t, p.Handle(context.Background(), task))
	require.NoError(t, p.Handle(context.Background(), task))
	assert.Len(t, stub.calls, 2, "guard 未配線では従来どおり両方処理する")
}

// **型エラーで actor を空にしてゲートを素通しさせない。** `ExtractActorIRI` が
// 型エラーで "" を返すと `authorizeActor` は「actor 欠落 = Process 側が弾く」と
// 解釈して素通しするが、`process()` は型エラーを握るので actor を読めてしまう。
// 結果、署名者 != actor の LD-Signature 検証・`activity.id` host ゲート・
// replay guard が全部飛ぶ (#2662)。
func TestInboxProcessor_TypeErrorDoesNotBypassActorGate(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://evil.example/users/m#main-key", priv)
	require.NoError(t, err)

	host := "evil.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://evil.example/users/m": {ID: "m", Host: &host, URI: uptr("https://evil.example/users/m")},
		},
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		// actor が embedded object。署名者は evil、actor は victim。
		{"object form actor", `{"id":"https://evil.example/a/1","type":"Follow","actor":{"id":"https://victim.example/users/bob"}}`},
		// 先行 field の型エラーで actor の decode 自体は成功するケース。
		{"preceding type error", `{"id":"https://evil.example/a/1","type":"Follow","published":1704067200000,"actor":"https://victim.example/users/bob"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
			payload := signedInboxPayload(t, key, []byte(tc.body))
			// drop は Handle が nil を返して Process に渡らない形で観測する
			// (retry させないため)。
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, payload),
			}))
			assert.Empty(t, stub.calls, "署名者と異なる actor を Process へ渡さない")
		})
	}
}

// unavailableKeyVerifier は鍵の lookup だけを落とす verifier。actor は解決でき
// るので、**署名が合わないのではなく確かめられなかった**状態を再現する (#3121)。
type unavailableKeyVerifier struct {
	actor    *model.User
	pubKey   string
	keyErr   error
	actorErr error
	// refetches counts RefetchPublicKey calls (#4437).
	refetches int
}

func (u *unavailableKeyVerifier) RefetchPublicKey(_, _ string) (bool, error) {
	u.refetches++
	return false, nil
}

func (u *unavailableKeyVerifier) ResolveSigner(_ string) (*model.User, error) {
	if u.actorErr != nil {
		return nil, u.actorErr
	}
	return u.actor, nil
}

func (u *unavailableKeyVerifier) PublicKeyForActor(_ string) (string, error) {
	if u.keyErr != nil {
		return "", u.keyErr
	}
	return u.pubKey, nil
}

func (u *unavailableKeyVerifier) PublicKeyForKeyID(actorID, _ string) (string, error) {
	return u.PublicKeyForActor(actorID)
}

// #3121: 署名を「確かめられなかった」ときは ack せず job に retry させる。
// ack すると DB 障害のあいだに届いた activity がそのまま失われる (inbox は
// enqueue した時点で 202 を返すので相手の再送は当てにできない)。
func TestInboxProcessor_VerificationUnavailableIsRetried(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)

	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	actor := &model.User{ID: "alice", Host: &host, URI: &aliceURI}
	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
	payload := signedInboxPayload(t, key, body)

	t.Run("確かめられなかったときは error を返す", func(t *testing.T) {
		boom := fmt.Errorf("%w: public key for actor %q: connection refused",
			federation.ErrLookupUnavailable, "alice")
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, &unavailableKeyVerifier{actor: actor, keyErr: boom}, nil, nil, nil, nil)
		tel := &recordingTelemetry{}
		p.SetDeliveryTelemetry(tel)

		err := p.Handle(context.Background(), driver.RawTask{
			TypeName: queue.TaskTypeInbox,
			Body:     mustEncode(t, payload),
		})
		require.ErrorIs(t, err, federation.ErrLookupUnavailable, "ack に潰している")
		assert.Empty(t, stub.calls, "検証を通していないのに Process へ流している")
		// **分類も見る。** signatureFailed のままだと Errored Instances 上で
		// 「相手の署名が壊れている」に見え、こちらの DB 障害が隠れる。
		require.Len(t, tel.outcomes, 1)
		assert.Equal(t, deliveryhealth.ClassProcessingError, tel.outcomes[0].Class)
	})

	// 鍵ではなく actor の lookup が引けなかった場合も同じ。**こちらのほうが
	// 先に走る**ので、塞がないと DB 障害のあいだ届いた activity はここで落ちる。
	t.Run("actor の lookup が引けないときも error を返す", func(t *testing.T) {
		boom := fmt.Errorf("%w: actor %q: connection refused",
			federation.ErrLookupUnavailable, aliceURI)
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, &unavailableKeyVerifier{actorErr: boom, pubKey: pub}, nil, nil, nil, nil)
		tel := &recordingTelemetry{}
		p.SetDeliveryTelemetry(tel)

		err := p.Handle(context.Background(), driver.RawTask{
			TypeName: queue.TaskTypeInbox,
			Body:     mustEncode(t, payload),
		})
		require.ErrorIs(t, err, federation.ErrLookupUnavailable, "ack に潰している")
		assert.Empty(t, stub.calls)
		require.Len(t, tel.outcomes, 1)
		assert.Equal(t, deliveryhealth.ClassProcessingError, tel.outcomes[0].Class)
	})

	// **対になる側も見る。** 両方 retry に倒す実装でも上だけなら緑になる。
	// 署名が合わない body は retry しても結果が変わらないので ack のまま。
	t.Run("署名検証の失敗は従来どおり ack", func(t *testing.T) {
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, &unavailableKeyVerifier{actor: actor, keyErr: errors.New("no key")}, nil, nil, nil, nil)
		tel := &recordingTelemetry{}
		p.SetDeliveryTelemetry(tel)

		require.NoError(t, p.Handle(context.Background(), driver.RawTask{
			TypeName: queue.TaskTypeInbox,
			Body:     mustEncode(t, payload),
		}))
		assert.Empty(t, stub.calls)
		require.Len(t, tel.outcomes, 1)
		assert.Equal(t, deliveryhealth.ClassSignatureFailed, tel.outcomes[0].Class)
	})

	// 正常系が通ることも見る (上 2 つは鍵を返さない経路なので、verify そのものを
	// 常に落とす変異でも両方緑になる)。
	t.Run("検証が通れば Process へ流す", func(t *testing.T) {
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, &unavailableKeyVerifier{actor: actor, pubKey: pub}, nil, nil, nil, nil)

		require.NoError(t, p.Handle(context.Background(), driver.RawTask{
			TypeName: queue.TaskTypeInbox,
			Body:     mustEncode(t, payload),
		}))
		require.Len(t, stub.calls, 1)
	})
}

// #3121: 転送 activity の認可も DB を読む (LD-Signature の creator を
// `ResolveActor` で解決し、その鍵を DB から引く)。理由を見ずに drop すると、
// DB 障害のあいだリレー経由の配送がまるごと消える。
func TestInboxProcessor_AuthorizeActorLookupUnavailableIsRetried(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	body := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://origin.example/users/alice#main-key"}}`)
	payload := signedInboxPayload(t, key, body)

	boom := fmt.Errorf("%w: actor %q: connection refused",
		federation.ErrLookupUnavailable, "https://origin.example/users/alice")
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor": {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
		},
		// creator (origin/alice) の解決だけ落とす。
		errByURI: map[string]error{"https://origin.example/users/alice": boom},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	p.SetLDSignatureVerifier(&stubLDVerifier{present: true, creator: "https://origin.example/users/alice#main-key", keyUserID: "alice"})
	tel := &recordingTelemetry{}
	p.SetDeliveryTelemetry(tel)

	err = p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	})
	require.ErrorIs(t, err, federation.ErrLookupUnavailable, "ack に潰している")
	assert.Empty(t, stub.calls)
	require.Len(t, tel.outcomes, 1)
	assert.Equal(t, deliveryhealth.ClassProcessingError, tel.outcomes[0].Class)
}

// #3121: Headers 無しの legacy / direct-enqueue 経路も同じ。LD-Signature の
// creator の鍵は DB から引くので、理由を見ずに drop すると消える。
func TestInboxProcessor_LegacyLDVerifyLookupUnavailableIsRetried(t *testing.T) {
	boom := fmt.Errorf("%w: ld-sig public key: connection refused", federation.ErrLookupUnavailable)
	body := []byte(`{"id":"https://remote.example/creates/1","type":"Create","actor":"https://remote.example/users/alice"}`)

	t.Run("確かめられなかったときは error を返す", func(t *testing.T) {
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)
		p.SetLDSignatureVerifier(&stubLDVerifier{err: boom})

		err := p.Handle(context.Background(), driver.RawTask{
			TypeName: queue.TaskTypeInbox,
			Body:     mustEncode(t, queue.InboxPayload{Body: body}),
		})
		require.ErrorIs(t, err, federation.ErrLookupUnavailable, "ack に潰している")
		assert.Empty(t, stub.calls)
	})

	// **対になる側。** 検証そのものの失敗は従来どおり drop する。
	t.Run("検証失敗は従来どおり drop", func(t *testing.T) {
		stub := &stubFedProcessor{}
		p := processors.NewInboxProcessor(stub, nil, nil, nil, nil, nil)
		p.SetLDSignatureVerifier(&stubLDVerifier{err: errors.New("bad signature")})

		require.NoError(t, p.Handle(context.Background(), driver.RawTask{
			TypeName: queue.TaskTypeInbox,
			Body:     mustEncode(t, queue.InboxPayload{Body: body}),
		}))
		assert.Empty(t, stub.calls)
	})
}

// **転送された actor 側の連合可否も見ること。**
//
// ブロック判定は HTTP 署名者にしか掛かっていなかったので、第三者 (リレー等) が
// 転送すると `blockedHosts` に入れたホストの actor でも LD-Signature が有効なら
// 処理されていた。`Announce` / `Like` / `Follow` / `Block` / `Flag` / `Move` /
// chat がそのまま通り、defederation が素通りする。
func TestInboxProcessor_ForwardedActorFromBlockedHostDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	// 署名者 = relay (ブロックしていない)。
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	blockedHost := "blocked.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor":         {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
			"https://blocked.example/users/alice": {ID: "alice", Host: &blockedHost, URI: uptr("https://blocked.example/users/alice")},
		},
	}
	stub := &stubFedProcessor{}
	// **ブロックしているのは転送元 (actor) のホストだけ。** 署名者は通る。
	p := processors.NewInboxProcessor(stub, verifier,
		&stubBlocker{blocked: func(h string) bool { return h == blockedHost }}, nil, nil, nil)
	p.SetLDSignatureVerifier(&stubLDVerifier{present: true, creator: "https://blocked.example/users/alice#main-key", keyUserID: "alice"})

	body := []byte(`{"id":"https://blocked.example/creates/1","type":"Create","actor":"https://blocked.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://blocked.example/users/alice#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}), "drop は sender へ retry を要求しない")
	require.Empty(t, stub.calls,
		"ブロックしたホストの actor は、転送経由でも処理しないこと")
}

// stubSoftwareBlocker refuses hosts in suspended (inboxSuspendedSoftware).
type stubSoftwareBlocker struct{ suspended map[string]bool }

func (s stubSoftwareBlocker) IsSuspended(host string) bool { return s.suspended[host] }

// **受信を拒否するソフトウェアの相手からの activity は処理しない (#3362)。**
// ドメインブロックと同じ場所で見るので、Delete も含めて拒否する。当たらない
// 相手は従来どおり処理する。
func TestInboxProcessor_SoftwareSuspendedHostDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"

	for _, tc := range []struct {
		name      string
		suspended bool
		body      string
	}{
		{"suspended follow", true, `{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`},
		{"suspended delete", true, `{"id":"https://remote.example/deletes/1","type":"Delete","actor":"https://remote.example/users/alice","object":"https://remote.example/notes/1"}`},
		{"not suspended", false, `{"id":"https://remote.example/follows/2","type":"Follow","actor":"https://remote.example/users/alice"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}, &stubBlocker{blocked: func(string) bool { return false }}, stubSoftwareBlocker{suspended: map[string]bool{host: tc.suspended}}, nil, nil)

			payload := signedInboxPayload(t, key, []byte(tc.body))
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, payload),
			}), "拒否は sender へ retry を要求しない")
			if tc.suspended {
				assert.Empty(t, stub.calls, "受信を拒否するソフトウェアの相手の activity は処理しないこと")
			} else {
				assert.NotEmpty(t, stub.calls, "当たらない相手の activity は処理すること")
			}
		})
	}
}

// **転送された actor のソフトウェアも見ること (#3362)。** 署名者 (リレー) は
// 当たらなくても、LD 署名の actor のホストが当たれば処理しない。
func TestInboxProcessor_ForwardedActorFromSoftwareSuspendedHostDropped(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	suspendedHost := "suspended.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor":           {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
			"https://suspended.example/users/alice": {ID: "alice", Host: &suspendedHost, URI: uptr("https://suspended.example/users/alice")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, &stubBlocker{blocked: func(string) bool { return false }}, stubSoftwareBlocker{suspended: map[string]bool{suspendedHost: true}}, nil, nil)
	p.SetLDSignatureVerifier(&stubLDVerifier{present: true, creator: "https://suspended.example/users/alice#main-key", keyUserID: "alice"})

	body := []byte(`{"id":"https://suspended.example/creates/1","type":"Create","actor":"https://suspended.example/users/alice","signature":{"type":"RsaSignature2017","creator":"https://suspended.example/users/alice#main-key"}}`)
	payload := signedInboxPayload(t, key, body)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	require.Empty(t, stub.calls, "受信を拒否するソフトウェアの actor は、転送経由でも処理しないこと")
}

// countingVerifier counts ResolveActor calls.
type countingVerifier struct {
	*stubVerifier
	resolved int
}

func (c *countingVerifier) ResolveSigner(uri string) (*model.User, error) {
	c.resolved++
	return c.stubVerifier.ResolveSigner(uri)
}

// **署名を検証する前に、keyId のホストで止めること (#3362)。** 検証は署名者の
// actor を解決して保存するので、拒否する相手の分まで行と通信が増える。
func TestInboxProcessor_SoftwareSuspendedHostStoppedBeforeVerification(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	// keyId のホストは大文字混じりでも、小文字にして判定する。
	key, err := activitypub.NewPrivateKey("https://Remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &countingVerifier{stubVerifier: &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}}

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, &stubBlocker{}, stubSoftwareBlocker{suspended: map[string]bool{host: true}}, nil, nil)

	payload := signedInboxPayload(t, key, []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`))
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, payload),
	}))
	assert.Zero(t, verifier.resolved, "拒否する相手の actor を解決しないこと")
	assert.Empty(t, stub.calls)
}

// **job の本文の形 (#3614) を経ても、worker で署名の検証が通り、受け付けた本文が
// 1 バイトも変わらずに処理へ渡ること。** 本文は base64 にせず埋め込む。
// Misskey の本文は < をエスケープしない (`bodyEscaped` で載り、読むときに
// 戻す)。詰まっていない JSON は文字列の形で載る。Digest と本文の照合は
// 受付 (`VerifyInboxAdmission`) で済んでいるので、worker が扱う本文はそのバイト列
// でなければならない。以前の形 (base64) の job も同じく通ること。
func TestInboxProcessor_VerifiesSignatureForEveryBodyShape(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"

	const head = `"id":"https://remote.example/notes/1/activity","type":"Create","actor":"https://remote.example/users/alice"`
	for name, tc := range map[string]struct {
		body  string
		shape string
	}{
		"compact":      {`{` + head + `,"object":{"content":"hello"}}`, `"body":{`},
		"misskey html": {`{` + head + `,"object":{"content":"<p>今日は &amp; 晴れ</p>"}}`, `"bodyEscaped":{`},
		"pretty":       {"{\n  " + head + ",\n  \"object\": {\"content\": \"<b>x</b>\"}\n}\n", `"bodyText":"`},
	} {
		t.Run(name, func(t *testing.T) {
			body := []byte(tc.body)
			payload := signedInboxPayload(t, key, body)
			compact, err := payload.MarshalCompactJSON()
			require.NoError(t, err)
			require.Contains(t, string(compact), tc.shape)
			legacy, err := json.Marshal(map[string]any{"body": body, "method": payload.Method, "path": payload.Path, "headers": payload.Headers})
			require.NoError(t, err)

			// current はこの版が積む形 (driver.CompactJobPayloads が false なら
			// legacy と同じ)。
			for enc, raw := range map[string][]byte{"current": mustEncode(t, payload), "compact": compact, "legacy": legacy} {
				verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}
				stub := &stubFedProcessor{}
				p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
				require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: raw}))
				require.Len(t, stub.calls, 1, "%s: signature must verify in the worker", enc)
				assert.Equal(t, tc.body, string(stub.calls[0]), "%s: the body must reach Process unchanged", enc)
			}
		})
	}
}

// **actor の読めない本文で、他ホストの id を再投函ガードに覚えさせない。**
//
// 以前は authorizeActor が actor 無しを素通しし、Process が「actor 無し」を成功
// として捨てていたので、`"actor": ""` の本文に付けた**他ホストの** id が覚えられた。
// 有効な鍵を持つ任意のリモートが、被害者の決定的な id (本家の Undo(Follow) など)
// を先に登録して、本物を重複として捨てさせられた (2026-10-31 の監査)。
func TestInboxProcessor_ActorlessBodyIsRejectedBeforeTheReplayGuard(t *testing.T) {
	for name, actor := range map[string]string{
		"empty string":      `""`,
		"number":            `123`,
		"object without id": `{"type":"Person"}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := []byte(`{"id":"https://victim.example/follows/1/2/undo","type":"Undo","actor":` + actor + `,"object":{"type":"Follow"}}`)
			verifier, payload := signedReplayFixture(t, body)

			stub := &stubFedProcessor{}
			guard := newMemReplayGuard()
			p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, guard)

			task := driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, payload)}
			require.NoError(t, p.Handle(context.Background(), task), "actor 無しは retry しても変わらないので ack する")
			assert.Empty(t, stub.calls, "actor の読めない本文を Process へ渡している")
			assert.Empty(t, guard.seen, "actor の読めない本文の id を再投函ガードが覚えている")
		})
	}
}

// **同じ id で中身の違う活動は再投函ではない。** 本家 Misskey の Undo(Follow) は
// `<Follow の id>/undo` の決定的な id を使い、違うのは `published` だけ。id を鍵に
// すると記録の期限の内側の 2 回目のフォロー解除が捨てられ、フォロワーのまま残る
// (2026-10-31 の監査)。鍵は署名が覆った本文のダイジェストにする。
func TestInboxProcessor_SameIDWithDifferentBodyIsNotAReplay(t *testing.T) {
	undo := func(published string) []byte {
		return []byte(`{"id":"https://remote.example/follows/alice/bob/undo","type":"Undo","actor":"https://remote.example/users/alice","object":{"id":"https://remote.example/follows/alice/bob","type":"Follow","actor":"https://remote.example/users/alice","object":"https://local.example/users/bob"},"published":"` + published + `"}`)
	}
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}
	first := signedInboxPayload(t, key, undo("2026-10-31T00:00:00.000Z"))
	second := signedInboxPayload(t, key, undo("2026-10-31T00:05:00.000Z"))

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, newMemReplayGuard())

	require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, first)}))
	require.Len(t, stub.calls, 1)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, second)}))
	assert.Len(t, stub.calls, 2, "同じ id でも本文が違えば処理すること")

	// 1 本目をそのまま投げ直すと、こちらは再投函として捨てる。
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, first)}))
	assert.Len(t, stub.calls, 2, "同じ本文の再投函を処理している")
}

// **同じ本文でも Date が違えば再投函ではない。** Elythia 自身の Follow は決定的な
// id で `published` を持たないので、解除してから記録の期限の内側の再フォローは本文が
// 同じバイト列になる。鍵に署名された Date を含めるので、送り直しは通り、捕まえた
// リクエストの再投函 (Date も同じ) は捨てる (2026-10-31 の監査のレビュー)。
func TestInboxProcessor_SameBodyWithNewDateIsNotAReplay(t *testing.T) {
	body := []byte(`{"id":"https://remote.example/follows/alice/bob","type":"Follow","actor":"https://remote.example/users/alice","object":"https://local.example/users/bob"}`)
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &aliceURI}, pubKey: pub}
	signedAt := func(when time.Time) queue.InboxPayload {
		req := httptest.NewRequest(http.MethodPost, "https://example.com/inbox", nil)
		req.Host = "example.com"
		req.Header.Set("Date", when.UTC().Format(http.TimeFormat))
		require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
		headers := map[string]string{}
		for _, h := range []string{"Signature", "Date", "Host", "Digest"} {
			if v := req.Header.Get(h); v != "" {
				headers[h] = v
			}
		}
		if headers["Host"] == "" {
			headers["Host"] = req.Host
		}
		return queue.InboxPayload{Body: body, Method: req.Method, Path: req.URL.RequestURI(), Headers: headers}
	}
	now := time.Now()
	first, second := signedAt(now.Add(-10*time.Second)), signedAt(now)

	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, newMemReplayGuard())
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, first)}))
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, second)}))
	assert.Len(t, stub.calls, 2, "同じ本文でも Date が違う送り直しは処理すること")

	require.NoError(t, p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeInbox, Body: mustEncode(t, second)}))
	assert.Len(t, stub.calls, 2, "Date も本文も同じ再投函を処理している")
}
