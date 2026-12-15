package processors_test

import (
	"context"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

type recordingErrorLog struct {
	mu      sync.Mutex
	entries []federrlog.Entry
}

func (r *recordingErrorLog) Record(e federrlog.Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, e)
}

func (r *recordingErrorLog) only(t *testing.T) federrlog.Entry {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	require.Len(t, r.entries, 1, "記録は 1 件")
	return r.entries[0]
}

const aliceURI = "https://remote.example/users/alice"

// localUsers is a KnownLocalUsers knowing the listed local users.
type localUsers []string

func (l localUsers) KnownLocalUser(id string) bool {
	for _, u := range l {
		if u == id {
			return true
		}
	}
	return false
}

func aliceKey(t *testing.T) (*activitypub.PrivateKey, string) {
	t.Helper()
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey(aliceURI+"#main-key", priv)
	require.NoError(t, err)
	return key, pub
}

func aliceUser() *model.User {
	host := "remote.example"
	uri := aliceURI
	return &model.User{ID: "alice", Host: &host, URI: &uri}
}

const followBody = `{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/u1"}`

// 受信の worker の署名の失敗は、失敗した段ごとの理由で、keyId から読んだ相手の URI と
// ホストで残す。個人の inbox 宛てなら、こちらの利用者も残す (#4419)。
func TestInboxFailureRecording_SignatureStages(t *testing.T) {
	key, pub := aliceKey(t)
	_, otherPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)

	cases := map[string]struct {
		verifier processors.SignatureVerifier
		mutate   func(p *queue.InboxPayload)
		want     string
	}{
		"actor cannot be fetched": {
			verifier: &stubVerifier{pubKey: pub},
			want:     federrlog.ReasonKeyFetchFailed,
		},
		"actor id is on another host": {
			verifier: &multiActorVerifier{pubKey: pub, errByURI: map[string]error{
				aliceURI: fmt.Errorf("fetch: %w", federation.ErrObjectHostMismatch),
			}},
			want: federrlog.ReasonKeyIDHostMismatch,
		},
		"no key": {
			verifier: &stubVerifier{actor: aliceUser()},
			want:     federrlog.ReasonKeyNotFound,
		},
		"wrong key": {
			verifier: &stubVerifier{actor: aliceUser(), pubKey: otherPub},
			want:     federrlog.ReasonSignatureInvalid,
		},
		"request cannot be rebuilt": {
			verifier: &stubVerifier{actor: aliceUser(), pubKey: pub},
			mutate:   func(p *queue.InboxPayload) { p.Path = "%zz" },
			want:     federrlog.ReasonSignatureMalformed,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			payload := signedInboxPayloadAt(t, key, []byte(followBody), "https://example.com/users/u1/inbox")
			if tc.mutate != nil {
				tc.mutate(&payload)
			}
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, tc.verifier, nil, nil, nil, nil)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			p.SetFederationErrorLocalUsers(localUsers{"u1"})

			require.NoError(t, runInbox(t, p, payload), "署名の失敗は今までどおり ack")
			assert.Empty(t, stub.calls)
			e := log.only(t)
			assert.Equal(t, federrlog.DirectionInbound, e.Direction)
			assert.Equal(t, tc.want, e.Reason)
			assert.Equal(t, "remote.example", e.Host)
			assert.Equal(t, aliceURI, e.ActorURI, "keyId から fragment を外した URI")
			if tc.mutate == nil {
				assert.Equal(t, "u1", e.LocalUserID, "個人の inbox の持ち主")
			}
			assert.Empty(t, e.ActivityType, "署名を確かめる前の本文は読まない")
			assert.False(t, e.Verified, "署名を確かめていない相手は申告として残す")
			assert.Error(t, e.Err)
		})
	}
}

// 読めない Signature ヘッダーは signature_malformed。相手は分からない。
func TestInboxFailureRecording_MalformedSignatureHeader(t *testing.T) {
	p := processors.NewInboxProcessor(&stubFedProcessor{}, &stubVerifier{}, nil, nil, nil, nil)
	log := &recordingErrorLog{}
	p.SetFederationErrorRecorder(log)
	require.NoError(t, runInbox(t, p, queue.InboxPayload{
		Body: []byte(followBody), Method: http.MethodPost, Path: "/inbox",
		Headers: map[string]string{"Signature": "garbage", "Host": "example.com"},
	}))
	e := log.only(t)
	assert.Equal(t, federrlog.ReasonSignatureMalformed, e.Reason)
	assert.Empty(t, e.Host)
	assert.Empty(t, e.LocalUserID, "共有の inbox")
}

// 署名を確かめた後の失敗 (actor の不一致・id のホスト・LD 署名・処理) は、確かめた
// 署名者と、署名が覆う本文の activity の種類と id で残す。
func TestInboxFailureRecording_AfterVerification(t *testing.T) {
	key, pub := aliceKey(t)
	cases := map[string]struct {
		body     string
		ld       *stubLDVerifier
		dispatch error
		want     string
		wantType string
		wantID   string
		wantErr  bool
	}{
		"actor mismatch": {
			body:     `{"id":"https://victim.example/deletes/1","type":"Delete","actor":"https://victim.example/users/v"}`,
			want:     federrlog.ReasonActorMismatch,
			wantType: "Delete", wantID: "https://victim.example/deletes/1",
		},
		"activity id on another host": {
			body:     `{"id":"https://other.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`,
			want:     federrlog.ReasonActivityIDHostMismatch,
			wantType: "Follow", wantID: "https://other.example/follows/1",
		},
		"no activity id": {
			body:     `{"type":"Follow","actor":"https://remote.example/users/alice"}`,
			want:     federrlog.ReasonInvalidActivity,
			wantType: "Follow",
		},
		"forbidden JSON-LD": {
			body:     followBody,
			ld:       &stubLDVerifier{forbiddenErr: errors.New("forbidden directive")},
			want:     federrlog.ReasonLDSignatureFailed,
			wantType: "Follow", wantID: "https://remote.example/follows/1",
		},
		"forwarded LD signature fails": {
			body:     `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/o","signature":{"type":"RsaSignature2017","creator":"https://origin.example/users/o#main-key"}}`,
			ld:       &stubLDVerifier{present: true, err: errors.New("crypto/rsa: verification error")},
			want:     federrlog.ReasonLDSignatureFailed,
			wantType: "Create", wantID: "https://origin.example/creates/1",
		},
		// 関係の無い投稿 (#4433) は ack して捨て、送ってきたサーバーごとに残す。
		"unrelated note": {
			body:     `{"id":"https://remote.example/creates/1","type":"Create","actor":"https://remote.example/users/alice","object":{"id":"https://remote.example/notes/1","type":"Note"}}`,
			dispatch: fmt.Errorf("handle create: %w", federation.ErrUnrelatedActivity),
			want:     federrlog.ReasonUnrelatedNote,
			wantType: "Create", wantID: "https://remote.example/creates/1",
		},
		"processing fails": {
			body:     followBody,
			dispatch: errors.New("boom"),
			want:     federrlog.ReasonProcessingFailed,
			wantType: "Follow", wantID: "https://remote.example/follows/1",
			wantErr: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			originHost := "origin.example"
			verifier := &multiActorVerifier{pubKey: pub, byURI: map[string]*model.User{
				aliceURI:                         aliceUser(),
				"https://origin.example/users/o": {ID: "o", Host: &originHost, URI: uptr("https://origin.example/users/o")},
			}}
			stub := &stubFedProcessor{returnFn: func([]byte) error { return tc.dispatch }}
			p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
			if tc.ld != nil {
				p.SetLDSignatureVerifier(tc.ld)
			}
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)

			err := runInbox(t, p, signedInboxPayload(t, key, []byte(tc.body)))
			if tc.wantErr {
				require.Error(t, err, "処理の失敗は今までどおり再試行させる")
			} else {
				require.NoError(t, err)
			}
			e := log.only(t)
			assert.Equal(t, tc.want, e.Reason)
			assert.Equal(t, "remote.example", e.Host, "確かめた署名者のホスト")
			assert.Equal(t, aliceURI, e.ActorURI)
			assert.Equal(t, tc.wantType, e.ActivityType)
			assert.Equal(t, tc.wantID, e.ActivityID)
			assert.True(t, e.Verified, "確かめた署名者")
		})
	}
}

// 署名を確かめた後の失敗は、keyId から読んだ値ではなく、確かめた署名者の URI と
// ホストで残す (keyId の URL と actor の URI が違う相手でも)。
func TestInboxFailureRecording_UsesVerifiedSigner(t *testing.T) {
	key, pub := aliceKey(t)
	host := "remote.example"
	verifier := &multiActorVerifier{pubKey: pub, byURI: map[string]*model.User{
		aliceURI: {ID: "alice", Host: &host, URI: uptr("https://remote.example/@alice")},
	}}
	p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
	log := &recordingErrorLog{}
	p.SetFederationErrorRecorder(log)
	body := `{"id":"https://victim.example/deletes/1","type":"Delete","actor":"https://victim.example/users/v"}`
	require.NoError(t, runInbox(t, p, signedInboxPayload(t, key, []byte(body))))
	e := log.only(t)
	assert.Equal(t, federrlog.ReasonActorMismatch, e.Reason)
	assert.Equal(t, "https://remote.example/@alice", e.ActorURI, "確かめた署名者の URI")
	assert.True(t, e.Verified)
}

// 署名は確かめられなかったが keyId から actor を解決できたときは、keyId の URL では
// なく解決した actor の URI で残す (fragment の無い keyId でも利用者の URI で引ける)。
// 確かめてはいないので verified は false。
func TestInboxFailureRecording_ResolvedButUnverifiedActor(t *testing.T) {
	priv, _, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice/main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	verifier := &multiActorVerifier{pubKey: "", byURI: map[string]*model.User{
		"https://remote.example/users/alice/main-key": {ID: "alice", Host: &host, URI: uptr(aliceURI)},
	}}
	p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
	log := &recordingErrorLog{}
	p.SetFederationErrorRecorder(log)
	require.NoError(t, runInbox(t, p, signedInboxPayload(t, key, []byte(followBody))))
	e := log.only(t)
	assert.Equal(t, federrlog.ReasonSignatureInvalid, e.Reason)
	assert.Equal(t, aliceURI, e.ActorURI, "解決した actor の URI")
	assert.False(t, e.Verified)
}

// 連合しないホスト (ブロック・許可リストの外) と自ホストの keyId は、取りに行って
// いないので残さない。どちらも今までどおり ack する。
func TestInboxFailureRecording_NotAllowedOrLocalKeyID(t *testing.T) {
	key, pub := aliceKey(t)
	for name, cause := range map[string]error{
		"blocked or outside the allowlist": fmt.Errorf("resolve: %w", federation.ErrHostNotAllowed),
		"self host":                        federation.ErrLocalActor,
	} {
		t.Run(name, func(t *testing.T) {
			verifier := &multiActorVerifier{pubKey: pub, errByURI: map[string]error{aliceURI: cause}}
			p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			require.NoError(t, runInbox(t, p, signedInboxPayload(t, key, []byte(followBody))))
			assert.Empty(t, log.entries)
		})
	}
}

// 失敗でないもの (成功・対応しない activity・ブロック・DB の障害) は残さない。
func TestInboxFailureRecording_NotRecorded(t *testing.T) {
	key, pub := aliceKey(t)
	cases := map[string]struct {
		verifier processors.SignatureVerifier
		blocker  processors.HostBlockChecker
		dispatch error
	}{
		"accepted":    {verifier: &stubVerifier{actor: aliceUser(), pubKey: pub}},
		"unsupported": {verifier: &stubVerifier{actor: aliceUser(), pubKey: pub}, dispatch: federation.ErrUnsupportedActivity},
		"local reference unavailable": {verifier: &stubVerifier{actor: aliceUser(), pubKey: pub},
			dispatch: federation.ErrInboundLocalReferenceUnavailable},
		"blocked host": {verifier: &stubVerifier{actor: aliceUser(), pubKey: pub},
			blocker: &stubBlocker{blocked: func(string) bool { return true }}},
		"lookup unavailable": {verifier: &multiActorVerifier{pubKey: pub, errByURI: map[string]error{
			aliceURI: fmt.Errorf("%w: db down", federation.ErrLookupUnavailable),
		}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stub := &stubFedProcessor{returnFn: func([]byte) error { return tc.dispatch }}
			p := processors.NewInboxProcessor(stub, tc.verifier, tc.blocker, nil, nil, nil)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			err := runInbox(t, p, signedInboxPayload(t, key, []byte(followBody)))
			if name == "lookup unavailable" {
				require.ErrorIs(t, err, federation.ErrLookupUnavailable, "DB の障害は今までどおり再試行させる")
			}
			assert.Empty(t, log.entries)
		})
	}
}

// 記録を書く先が壊れていても、受信の結果は記録しないときと同じ (#4419)。
func TestInboxFailureRecording_DoesNotChangeOutcome(t *testing.T) {
	key, pub := aliceKey(t)
	_, otherPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	for name, v := range map[string]*stubVerifier{
		"signature fails": {actor: aliceUser(), pubKey: otherPub},
		"accepted":        {actor: aliceUser(), pubKey: pub},
	} {
		t.Run(name, func(t *testing.T) {
			payload := signedInboxPayload(t, key, []byte(followBody))
			plain := processors.NewInboxProcessor(&stubFedProcessor{}, v, nil, nil, nil, nil)
			want := runInbox(t, plain, payload)

			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, v, nil, nil, nil, nil)
			buf := federrlog.NewBuffer(failingTarget{}, fixedIDs{}, time.Hour)
			p.SetFederationErrorRecorder(buf)
			assert.Equal(t, want, runInbox(t, p, payload))
			buf.FlushNow()
		})
	}
}

type failingTarget struct{}

func (failingTarget) InsertFederationErrors([]model.FederationError) error {
	return errors.New("db down")
}

type fixedIDs struct{}

func (fixedIDs) Generate(time.Time) string { return "id" }

// 送信の失敗は、401・403・その他の 4xx・5xx・接続の失敗・タイムアウトを残し、
// こちらの利用者 (署名者) と activity を添える。相手の actor は残さない (#4419)。
func TestDeliverFailureRecording(t *testing.T) {
	cases := map[string]struct {
		signer     *stubSigner
		want       string
		wantStatus int
	}{
		"401":     {signer: &stubSigner{resp: okResponse(http.StatusUnauthorized)}, want: federrlog.ReasonUnauthorized, wantStatus: 401},
		"403":     {signer: &stubSigner{resp: okResponse(http.StatusForbidden)}, want: federrlog.ReasonForbidden, wantStatus: 403},
		"400":     {signer: &stubSigner{resp: okResponse(http.StatusBadRequest)}, want: federrlog.ReasonClientError, wantStatus: 400},
		"503":     {signer: &stubSigner{resp: okResponse(http.StatusServiceUnavailable)}, want: federrlog.ReasonServerError, wantStatus: 503},
		"refused": {signer: &stubSigner{err: errors.New("dial tcp 192.0.2.1:443: connect: connection refused")}, want: federrlog.ReasonConnectionFailed},
		"timeout": {signer: &stubSigner{err: fmt.Errorf("post: %w", context.DeadlineExceeded)}, want: federrlog.ReasonTimeout},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := processors.NewDeliverProcessor(tc.signer, nil, nil, nil, nil, nil)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			payload := makePayload(t)
			payload.SignerUserID = "u1"
			payload.Body = []byte(`{"id":"https://example.com/notes/1/activity","type":"Create"}`)
			_ = p.Handle(context.Background(), makeTask(t, payload))

			e := log.only(t)
			assert.Equal(t, federrlog.DirectionOutbound, e.Direction)
			assert.Equal(t, tc.want, e.Reason)
			assert.Equal(t, "remote.example", e.Host)
			assert.Empty(t, e.ActorURI)
			assert.Equal(t, "u1", e.LocalUserID)
			assert.Equal(t, "Create", e.ActivityType)
			assert.Equal(t, "https://example.com/notes/1/activity", e.ActivityID)
			assert.Equal(t, tc.wantStatus, e.HTTPStatus)
			assert.True(t, e.Verified, "こちらが送った配送")
		})
	}
}

// 404・410・429・成功と、ブロックや配信停止による見送りは残さない。こちら側の失敗
// (署名鍵が読めない) も残さない。
func TestDeliverFailureRecording_NotRecorded(t *testing.T) {
	for _, status := range []int{200, 202, 404, 410, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			p := processors.NewDeliverProcessor(&stubSigner{resp: okResponse(status)}, nil, nil, nil, nil, nil)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			_ = p.Handle(context.Background(), makeTask(t, makePayload(t)))
			assert.Empty(t, log.entries)
		})
	}
	t.Run("skipped by the gate", func(t *testing.T) {
		signer := &stubSigner{resp: okResponse(http.StatusUnauthorized)}
		p := processors.NewDeliverProcessor(signer, skipAllGate{}, nil, nil, nil, nil)
		log := &recordingErrorLog{}
		p.SetFederationErrorRecorder(log)
		require.NoError(t, p.Handle(context.Background(), makeTask(t, makePayload(t))))
		assert.Empty(t, log.entries)
		assert.Empty(t, signer.gotURL, "送っていない")
	})
	t.Run("broken signing key", func(t *testing.T) {
		p := processors.NewDeliverProcessor(&stubSigner{resp: okResponse(http.StatusOK)}, nil, nil, nil, nil, nil)
		log := &recordingErrorLog{}
		p.SetFederationErrorRecorder(log)
		payload := makePayload(t)
		payload.KeyPEM = "NOT A PEM"
		require.Error(t, p.Handle(context.Background(), makeTask(t, payload)))
		assert.Empty(t, log.entries)
	})
}

// Ed25519 の署名を 4xx で断られ、RSA で送り直したことを残す。送り直しが成功すれば
// 記録はその 1 件だけ。
func TestDeliverFailureRecording_Ed25519Fallback(t *testing.T) {
	signer := &recordingSigner{responses: []*http.Response{okResponse(http.StatusUnauthorized), okResponse(http.StatusAccepted)}}
	p := processors.NewDeliverProcessor(signer, nil, nil, nil, nil, nil)
	log := &recordingErrorLog{}
	p.SetFederationErrorRecorder(log)
	payload := makePayload(t)
	payload.Ed25519KeyID = "https://example.com/users/u1#ed25519-key"
	payload.Ed25519PrivPEM = generateTestEd25519Key(t)
	payload.ActivityKind = "Follow"
	payload.Body = []byte(`not json`)

	require.NoError(t, p.Handle(context.Background(), makeTask(t, payload)))
	require.Len(t, signer.calls, 2)
	e := log.only(t)
	assert.Equal(t, federrlog.ReasonEd25519Rejected, e.Reason)
	assert.Equal(t, 401, e.HTTPStatus)
	assert.Equal(t, "Follow", e.ActivityType, "本文が読めなければ job の種別")
}

// 記録を書く先が壊れていても、送信の結果は記録しないときと同じ (#4419)。
func TestDeliverFailureRecording_DoesNotChangeOutcome(t *testing.T) {
	for _, status := range []int{401, 503, 202} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			plain := processors.NewDeliverProcessor(&stubSigner{resp: okResponse(status)}, nil, nil, nil, nil, nil)
			want := plain.Handle(context.Background(), makeTask(t, makePayload(t)))

			p := processors.NewDeliverProcessor(&stubSigner{resp: okResponse(status)}, nil, nil, nil, nil, nil)
			buf := federrlog.NewBuffer(failingTarget{}, fixedIDs{}, time.Hour)
			p.SetFederationErrorRecorder(buf)
			got := p.Handle(context.Background(), makeTask(t, makePayload(t)))
			if want == nil {
				assert.NoError(t, got)
			} else {
				assert.EqualError(t, got, want.Error())
			}
			buf.FlushNow()
		})
	}
}

// 個人の inbox の持ち主は、実在するローカルの利用者のときだけ残す (path は相手が
// 好きに書けるため)。
func TestInboxFailureRecording_OnlyExistingLocalUser(t *testing.T) {
	key, _ := aliceKey(t)
	_, otherPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	for target, want := range map[string]string{
		"https://example.com/users/u1/inbox":     "u1",
		"https://example.com/users/nobody/inbox": "",
		"https://example.com/users/remote/inbox": "",
	} {
		p := processors.NewInboxProcessor(&stubFedProcessor{}, &stubVerifier{actor: aliceUser(), pubKey: otherPub}, nil, nil, nil, nil)
		log := &recordingErrorLog{}
		p.SetFederationErrorRecorder(log)
		p.SetFederationErrorLocalUsers(localUsers{"u1"})
		require.NoError(t, runInbox(t, p, signedInboxPayloadAt(t, key, []byte(followBody), target)))
		assert.Equal(t, want, log.only(t).LocalUserID, target)
	}
}

// 消えた相手 (鍵の取得が 404・410) の受信は残さない。ほかの status は残し、status も添える。
func TestInboxFailureRecording_GoneKeyFetch(t *testing.T) {
	key, pub := aliceKey(t)
	for status, recorded := range map[int]bool{404: false, 410: false, 503: true} {
		verifier := &multiActorVerifier{pubKey: pub, errByURI: map[string]error{
			aliceURI: fmt.Errorf("fetch actor: %w", &activitypub.StatusError{StatusCode: status, Status: fmt.Sprint(status)}),
		}}
		p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
		log := &recordingErrorLog{}
		p.SetFederationErrorRecorder(log)
		body := `{"id":"https://remote.example/users/alice#delete","type":"Delete","actor":"https://remote.example/users/alice","object":"https://remote.example/users/alice"}`
		require.NoError(t, runInbox(t, p, signedInboxPayload(t, key, []byte(body))))
		if !recorded {
			assert.Empty(t, log.entries, "status %d", status)
			continue
		}
		e := log.only(t)
		assert.Equal(t, federrlog.ReasonKeyFetchFailed, e.Reason)
		assert.Equal(t, status, e.HTTPStatus)
	}
}

// 転送の LD 署名の creator が連合しないホスト・自ホストなら、取りに行っていないので残さない。
func TestInboxFailureRecording_LDCreatorNotAllowedOrLocal(t *testing.T) {
	key, pub := aliceKey(t)
	for name, cause := range map[string]error{
		"blocked":   federation.ErrHostNotAllowed,
		"self host": federation.ErrLocalActor,
	} {
		t.Run(name, func(t *testing.T) {
			verifier := &multiActorVerifier{pubKey: pub,
				byURI:    map[string]*model.User{aliceURI: aliceUser()},
				errByURI: map[string]error{"https://origin.example/users/o": cause}}
			p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
			p.SetLDSignatureVerifier(&stubLDVerifier{present: true})
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			body := `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/o","signature":{"type":"RsaSignature2017","creator":"https://origin.example/users/o#main-key"}}`
			require.NoError(t, runInbox(t, p, signedInboxPayload(t, key, []byte(body))))
			assert.Empty(t, log.entries)
		})
	}
}

// こちらの DB の障害で処理が落ちたものは、相手の失敗として残さない。再試行は今までどおり。
func TestInboxFailureRecording_LocalInfraErrorsNotRecorded(t *testing.T) {
	key, pub := aliceKey(t)
	for name, cause := range map[string]error{
		"lookup unavailable":        fmt.Errorf("%w: db down", federation.ErrLookupUnavailable),
		"local reference failure":   fmt.Errorf("%w: db down", federation.ErrInboundLocalReferenceFailure),
		"postgres admin shutdown":   fmt.Errorf("insert note: %w", &pgconn.PgError{Code: "57P01"}),
		"postgres connection":       fmt.Errorf("insert note: %w", &pgconn.PgError{Code: "08006"}),
		"postgres serialization":    fmt.Errorf("insert note: %w", &pgconn.PgError{Code: "40001"}),
		"postgres too many clients": fmt.Errorf("insert note: %w", &pgconn.PgError{Code: "53300"}),
		"postgres io error":         fmt.Errorf("insert note: %w", &pgconn.PgError{Code: "58030"}),
		"bad connection":            fmt.Errorf("query: %w", sqldriver.ErrBadConn),
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubFedProcessor{returnFn: func([]byte) error { return cause }}
			p := processors.NewInboxProcessor(stub, &stubVerifier{actor: aliceUser(), pubKey: pub}, nil, nil, nil, nil)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			err := runInbox(t, p, signedInboxPayload(t, key, []byte(followBody)))
			require.Error(t, err, "再試行させる")
			assert.ErrorIs(t, err, cause)
			assert.Empty(t, log.entries)
		})
	}
}

// PostgreSQL のデータのエラー (相手の本文が原因のことがある) は processing_failed として残す。
func TestInboxFailureRecording_DataErrorIsRecorded(t *testing.T) {
	key, pub := aliceKey(t)
	for _, code := range []string{"23505", "22001"} {
		cause := fmt.Errorf("insert note: %w", &pgconn.PgError{Code: code})
		p := processors.NewInboxProcessor(&stubFedProcessor{returnFn: func([]byte) error { return cause }},
			&stubVerifier{actor: aliceUser(), pubKey: pub}, nil, nil, nil, nil)
		log := &recordingErrorLog{}
		p.SetFederationErrorRecorder(log)
		require.Error(t, runInbox(t, p, signedInboxPayload(t, key, []byte(followBody))))
		assert.Equal(t, federrlog.ReasonProcessingFailed, log.only(t).Reason, code)
	}
}

// 署名者の解決と LD 署名の creator の解決で起きたこちらの DB の障害と、creator の
// 404・410 は残さない。
func TestInboxFailureRecording_ResolveInfraAndGoneNotRecorded(t *testing.T) {
	key, pub := aliceKey(t)
	infra := fmt.Errorf("find actor: %w", &pgconn.PgError{Code: "08006"})
	gone := fmt.Errorf("fetch: %w", &activitypub.StatusError{StatusCode: 410})
	t.Run("signer lookup", func(t *testing.T) {
		verifier := &multiActorVerifier{pubKey: pub, errByURI: map[string]error{aliceURI: infra}}
		p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
		log := &recordingErrorLog{}
		p.SetFederationErrorRecorder(log)
		_ = runInbox(t, p, signedInboxPayload(t, key, []byte(followBody)))
		assert.Empty(t, log.entries)
	})
	for name, cause := range map[string]error{"creator infra": infra, "creator gone": gone} {
		t.Run(name, func(t *testing.T) {
			verifier := &multiActorVerifier{pubKey: pub,
				byURI:    map[string]*model.User{aliceURI: aliceUser()},
				errByURI: map[string]error{"https://origin.example/users/o": cause}}
			p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
			p.SetLDSignatureVerifier(&stubLDVerifier{present: true})
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			body := `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/o","signature":{"type":"RsaSignature2017","creator":"https://origin.example/users/o#main-key"}}`
			_ = runInbox(t, p, signedInboxPayload(t, key, []byte(body)))
			assert.Empty(t, log.entries)
		})
	}
}
