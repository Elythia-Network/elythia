package processors_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

// 相手が鍵を作り直したら、検証に失敗したところで actor を取り直し、新しい鍵で確かめ
// 直して受け取る (#4437)。取り直しても合わなければ、今までどおり捨てる。
func TestInboxProcessor_RefetchesKeyAfterVerifyFailure(t *testing.T) {
	newPriv, newPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", newPriv)
	require.NoError(t, err)
	_, oldPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)

	for _, tc := range []struct {
		name      string
		stored    string // the key stored before the activity
		refetched string // the key the refetch finds ("" = refetch gives nothing)
		accepted  bool
		refetches int
	}{
		{name: "rotated key is refetched", stored: oldPub, refetched: newPub, accepted: true, refetches: 1},
		{name: "refetch finds the same wrong key", stored: oldPub, accepted: false, refetches: 1},
		{name: "no stored key, refetch finds it", stored: "", refetched: newPub, accepted: true, refetches: 1},
		{name: "stored key verifies, no refetch", stored: newPub, accepted: true, refetches: 0},
		{name: "refetch succeeds but the key still does not match", stored: oldPub, refetched: oldPub, accepted: false, refetches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier := &stubVerifier{
				actor:        &model.User{ID: "alice", Host: &host, URI: &aliceURI},
				pubKey:       tc.stored,
				refetchedKey: tc.refetched,
			}
			stub := &stubFedProcessor{}
			p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{
				TypeName: queue.TaskTypeInbox,
				Body:     mustEncode(t, signedInboxPayload(t, key, body)),
			}))
			assert.Equal(t, tc.refetches, verifier.refetches)
			if tc.accepted {
				assert.Len(t, stub.calls, 1, "the activity was dropped")
			} else {
				assert.Empty(t, stub.calls)
			}
		})
	}
}

// 鍵が引けない (DB の障害) ときは取り直さない。取り直しても DB に書けず、相手への
// 取得だけが増える。今までどおり送り直させる。
func TestInboxProcessor_NoKeyRefetchOnLookupFailure(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	actor := &model.User{ID: "alice", Host: &host, URI: &aliceURI}
	boom := fmt.Errorf("%w: public key for actor %q: connection refused", federation.ErrLookupUnavailable, "alice")
	verifier := &unavailableKeyVerifier{actor: actor, pubKey: pub, keyErr: boom}
	p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
	err = p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, signedInboxPayload(t, key, body)),
	})
	require.ErrorIs(t, err, federation.ErrLookupUnavailable)
	assert.Zero(t, verifier.refetches)
}

// 取り直す先は、保存してある actor の URI (keyId から作った URI ではない)。
func TestInboxProcessor_RefetchesTheStoredActorURI(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	host := "remote.example"
	stored := "https://remote.example/users/alice-canonical"
	verifier := &stubVerifier{actor: &model.User{ID: "alice", Host: &host, URI: &stored}, refetchedKey: pub}
	p := processors.NewInboxProcessor(&stubFedProcessor{}, verifier, nil, nil, nil, nil)
	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, signedInboxPayload(t, key, body)),
	}))
	assert.Equal(t, stored, verifier.refetchedURI)
}

// TestInboxProcessor_BusySignerDomainIsRetried pins that an activity whose
// signer could not be checked because the signer's domain is busy is retried
// instead of being acknowledged.
func TestInboxProcessor_BusySignerDomainIsRetried(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		level string
	}{
		{"busy domain", federation.ErrSignerFetchBusy, "level=INFO"},
		{"database failure", fmt.Errorf("%w: db", federation.ErrLookupUnavailable), "level=ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) { testUnavailableSignerIsRetried(t, tc.err, tc.level) })
	}
}

func testUnavailableSignerIsRetried(t *testing.T, refetchErr error, level string) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	priv, _, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	_, oldPub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	host := "remote.example"
	aliceURI := "https://remote.example/users/alice"
	verifier := &stubVerifier{
		actor:      &model.User{ID: "alice", Host: &host, URI: &aliceURI},
		pubKey:     oldPub,
		refetchErr: refetchErr,
	}
	stub := &stubFedProcessor{}
	p := processors.NewInboxProcessor(stub, verifier, nil, nil, nil, nil)
	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice"}`)
	err = p.Handle(context.Background(), driver.RawTask{
		TypeName: queue.TaskTypeInbox,
		Body:     mustEncode(t, signedInboxPayload(t, key, body)),
	})
	assert.ErrorIs(t, err, federation.ErrLookupUnavailable)
	assert.NotErrorIs(t, err, driver.ErrSkipRetry)
	assert.Empty(t, stub.calls)
	assert.Contains(t, logs.String(), level+` msg="inbox: cannot verify signature`)
}
