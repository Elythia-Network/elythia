package queue

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 受信の job の送り元の IP (#4339) が、どちらの書き方 (#3614 の compact と、以前の形) でも
// 書いて読み戻したときに残る。wire の形を書き換えたときに黙って落ちないようにする。
func TestInboxPayload_RemoteIPSurvivesRoundTrip(t *testing.T) {
	p := InboxPayload{
		Body:     []byte(`{"type":"Follow","actor":"https://remote.example/users/a"}`),
		Method:   "POST",
		Path:     "/inbox",
		Headers:  map[string]string{"Signature": `keyId="https://remote.example/users/a#main-key"`},
		RemoteIP: "2001:db8::1",
	}
	compact, err := p.MarshalCompactJSON()
	require.NoError(t, err)
	plain, err := json.Marshal(inboxPayloadPlain(p))
	require.NoError(t, err)
	for name, raw := range map[string][]byte{"compact": compact, "plain": plain} {
		got, err := DecodeInboxPayload(raw)
		require.NoError(t, err, name)
		assert.Equal(t, "2001:db8::1", got.RemoteIP, name)
		assert.JSONEq(t, string(p.Body), string(got.Body), name)
	}

	// 項目を持たない以前の版の job は、空として読む (記録しない)。
	old, err := DecodeInboxPayload([]byte(`{"body":{"type":"Follow"},"method":"POST","path":"/inbox"}`))
	require.NoError(t, err)
	assert.Empty(t, old.RemoteIP)
}
