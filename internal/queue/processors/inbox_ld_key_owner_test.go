package processors_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

// newForwardProcessor wires a relay signer plus two origin actors (alice and
// eve) so that a forwarded activity can name either of them.
func newForwardProcessor(t *testing.T, ld *stubLDVerifier) (*processors.InboxProcessor, *stubFedProcessor, *activitypub.PrivateKey) {
	t.Helper()
	originHost := "origin.example"
	return newForwardProcessorWithAlice(t, ld, &model.User{ID: "alice", Host: &originHost, URI: uptr("https://origin.example/users/alice")})
}

// newForwardProcessorWithAlice is newForwardProcessor with the user the
// resolver returns for alice's URI replaced (nil included).
func newForwardProcessorWithAlice(t *testing.T, ld *stubLDVerifier, alice *model.User) (*processors.InboxProcessor, *stubFedProcessor, *activitypub.PrivateKey) {
	t.Helper()
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://relay.example/actor#main-key", priv)
	require.NoError(t, err)

	relayHost := "relay.example"
	otherHost := "other.example"
	verifier := &multiActorVerifier{
		pubKey: pub,
		byURI: map[string]*model.User{
			"https://relay.example/actor":        {ID: "relay", Host: &relayHost, URI: uptr("https://relay.example/actor")},
			"https://origin.example/users/alice": alice,
			"https://other.example/users/eve":    {ID: "eve", Host: &otherHost, URI: uptr("https://other.example/users/eve")},
		},
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	p.SetLDSignatureVerifier(ld)
	return p, stub, key
}

// 転送された活動の actor と照合する利用者は、LD-Signature の検証に実際に使われた
// 鍵の持ち主でなければならない。verifier が別の利用者の鍵で検証したと報告したら、
// 本文の creator が actor を指していても捨てる。
func TestInboxProcessor_ForwardedLDSig_KeyOwnerMustBeTheResolvedCreator(t *testing.T) {
	const aliceKey = "https://origin.example/users/alice#main-key"
	const eveKey = "https://other.example/users/eve#main-key"
	body := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"` + aliceKey + `"}}`)

	tests := []struct {
		name      string
		ld        *stubLDVerifier
		wantCalls int
	}{
		{
			name:      "same creator and same owner is accepted",
			ld:        &stubLDVerifier{present: true, creator: aliceKey, keyUserID: "alice"},
			wantCalls: 1,
		},
		{
			name: "key belongs to another user",
			ld:   &stubLDVerifier{present: true, creator: aliceKey, keyUserID: "eve"},
		},
		{
			name: "key owner is not reported",
			ld:   &stubLDVerifier{present: true, creator: aliceKey},
		},
		{
			name: "verifier used a different creator",
			ld:   &stubLDVerifier{present: true, creator: eveKey, keyUserID: "alice"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, stub, key := newForwardProcessor(t, tc.ld)
			log := &recordingErrorLog{}
			p.SetFederationErrorRecorder(log)
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, signedInboxPayload(t, key, body)),
			}))
			require.Len(t, stub.calls, tc.wantCalls)
			if tc.wantCalls == 0 {
				e := log.only(t)
				require.Equal(t, federrlog.ReasonActorMismatch, e.Reason)
				require.ErrorContains(t, e.Err, "key owner", "鍵の持ち主の照合で落ちていること")
			}
		})
	}
}

// 生の本文から creator を読むときは、verifier と同じく完全一致のキーだけを読む。
// 大文字小文字だけが違うキーを creator として拾うと、verifier が検証に使う
// creator と食い違う。
//
// **この stub は実際の verifier とは逆向きに作ってある。** 実際の verifier は
// 完全一致の creator (eve) で検証する。ここでは「畳んだ側の creator (alice) を、
// その持ち主の鍵で検証した」と報告させ、生の本文の読み方だけを試す。読み方が
// 揃っていれば、照合する利用者は完全一致の creator の持ち主 (eve) になり、
// verifier の報告と合わずに捨てられる。実際の形を本物の verifier で通すのは
// TestInboxProcessor_ForwardedLDSig_FoldedCreatorDoesNotAuthenticate。
func TestInboxProcessor_ForwardedLDSig_CreatorIsReadByExactKey(t *testing.T) {
	const aliceKey = "https://origin.example/users/alice#main-key"
	const eveKey = "https://other.example/users/eve#main-key"

	tests := []struct {
		name string
		body string
	}{
		{
			name: "folded key inside signature",
			body: `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"` + eveKey + `","Creator":"` + aliceKey + `"}}`,
		},
		{
			name: "folded signature key at the top level",
			body: `{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"` + eveKey + `"},"Signature":{"creator":"` + aliceKey + `"}}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, stub, key := newForwardProcessor(t, &stubLDVerifier{present: true, creator: aliceKey, keyUserID: "alice"})
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, signedInboxPayload(t, key, []byte(tc.body))),
			}))
			require.Empty(t, stub.calls)
		})
	}
}

// 解決した利用者が無い、または ID を持たないときは、verifier が鍵の持ち主を
// 報告していなくても (空どうしで) 一致とみなさない。
func TestInboxProcessor_ForwardedLDSig_UnidentifiedCreatorIsDropped(t *testing.T) {
	const aliceKey = "https://origin.example/users/alice#main-key"
	body := []byte(`{"id":"https://origin.example/creates/1","type":"Create","actor":"https://origin.example/users/alice","signature":{"type":"RsaSignature2017","creator":"` + aliceKey + `"}}`)
	originHost := "origin.example"

	tests := []struct {
		name      string
		alice     *model.User
		keyUserID string
	}{
		{name: "resolved user has no id", alice: &model.User{Host: &originHost, URI: uptr("https://origin.example/users/alice")}},
		{name: "resolver returns no user", alice: nil, keyUserID: "alice"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, stub, key := newForwardProcessorWithAlice(t, &stubLDVerifier{present: true, creator: aliceKey, keyUserID: tc.keyUserID}, tc.alice)
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, signedInboxPayload(t, key, body)),
			}))
			require.Empty(t, stub.calls)
		})
	}
}
