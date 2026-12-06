package processors_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

type stubRelayIDs struct{ relayHost string }

func (s stubRelayIDs) RelayIDOf(actor *model.User) (string, bool) {
	if actor != nil && actor.Host != nil && *actor.Host == s.relayHost {
		return "relay1", true
	}
	return "", false
}

type receiptRecorder struct{ got []string }

func (r *receiptRecorder) RecordReceipt(relayID, kind string) {
	r.got = append(r.got, relayID+" "+kind)
}

// 署名を確かめた送り主が購読中のリレーなら、そのリレーの受信として種別ごとに
// 数える (#3059)。認可で落ちる配送 (元の著者が署名しない転送など) も、リレーが
// 届けてはいるので数える。リレーでない送り主と、ブロックした相手は数えない。
func TestInboxProcessor_RecordsRelayReceipts(t *testing.T) {
	t.Run("relay", func(t *testing.T) {
		payload, v, host := signedInboxFixture(t, []byte(`{"id":"https://remote.example/announces/1","type":"Announce","actor":"https://remote.example/users/alice","object":"https://else.example/notes/1"}`))
		rec := &receiptRecorder{}
		p := processors.NewInboxProcessor(&stubFedProcessor{}, v, nil, nil, nil, nil)
		p.SetRelayReceipts(stubRelayIDs{relayHost: host}, rec)
		require.NoError(t, runInbox(t, p, payload))
		assert.Equal(t, []string{"relay1 Announce"}, rec.got)
	})
	t.Run("not a relay", func(t *testing.T) {
		payload, v, _ := signedInboxFixture(t, []byte(`{"id":"https://remote.example/follows/r2","type":"Follow","actor":"https://remote.example/users/alice"}`))
		rec := &receiptRecorder{}
		p := processors.NewInboxProcessor(&stubFedProcessor{}, v, nil, nil, nil, nil)
		p.SetRelayReceipts(stubRelayIDs{relayHost: "relay.example"}, rec)
		require.NoError(t, runInbox(t, p, payload))
		assert.Empty(t, rec.got)
	})
	t.Run("forwarded but unauthorized", func(t *testing.T) {
		payload, v, host := signedInboxFixture(t, []byte(`{"id":"https://other.example/notes/1/activity","type":"Create","actor":"https://other.example/users/mallory","object":{"type":"Note"}}`))
		rec := &receiptRecorder{}
		p := processors.NewInboxProcessor(&stubFedProcessor{}, v, nil, nil, nil, nil)
		p.SetRelayReceipts(stubRelayIDs{relayHost: host}, rec)
		_ = runInbox(t, p, payload)
		assert.Equal(t, []string{"relay1 Create/Note"}, rec.got, "認可で落ちた転送も、リレーが届けた受信に数える")
	})
	t.Run("blocked", func(t *testing.T) {
		payload, v, host := signedInboxFixture(t, []byte(`{"id":"https://remote.example/announces/b","type":"Announce","actor":"https://remote.example/users/alice","object":"https://else.example/notes/1"}`))
		rec := &receiptRecorder{}
		p := processors.NewInboxProcessor(&stubFedProcessor{}, v, &stubBlocker{blocked: func(h string) bool { return h == host }}, nil, nil, nil)
		p.SetRelayReceipts(stubRelayIDs{relayHost: host}, rec)
		require.NoError(t, runInbox(t, p, payload))
		assert.Empty(t, rec.got, "ブロックした相手の配送を数えた")
	})
	t.Run("unwired", func(t *testing.T) {
		payload, v, _ := signedInboxFixture(t, []byte(`{"id":"https://remote.example/follows/r3","type":"Follow","actor":"https://remote.example/users/alice"}`))
		p := processors.NewInboxProcessor(&stubFedProcessor{}, v, nil, nil, nil, nil)
		require.NoError(t, runInbox(t, p, payload))
	})
}
