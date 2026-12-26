package processors_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
)

// An activity wrapped in a one-element array (#1185) passes the worker's gates,
// with the real LD-Signature verifier, and is processed. The gates look at the
// element that is processed, so wrapping does not get anything past them.
func TestInboxProcessor_SingletonArray(t *testing.T) {
	const noteURI = "https://m.example/users/bob/statuses/1"
	create := func(extra map[string]any) map[string]any {
		doc := map[string]any{
			"@context": "https://www.w3.org/ns/activitystreams",
			"id":       noteURI + "/activity",
			"type":     "Create",
			"actor":    ldFwdVictimURI,
			"object": map[string]any{
				"id": noteURI, "type": "Note", "attributedTo": ldFwdVictimURI, "content": "hello",
				"to": []any{"https://www.w3.org/ns/activitystreams#Public"},
			},
		}
		for k, v := range extra {
			doc[k] = v
		}
		return doc
	}
	signature := map[string]any{"type": "RsaSignature2017", "creator": ldFwdVictimKeyID, "signatureValue": "AAAA"}
	for _, tc := range []struct {
		name string
		body any
		// forwarded sends it with mallory's HTTP signature instead of bob's.
		forwarded bool
		want      bool
	}{
		{"wrapped", []any{create(nil)}, false, true},
		{"wrapped with an LD signature", []any{create(map[string]any{"signature": signature})}, false, true},
		{"wrapped with an LD signature and a graph", []any{create(map[string]any{"signature": signature, "@graph": []any{}})}, false, false},
		{"wrapped activity of another actor", []any{create(nil)}, true, false},
		{"wrapped activity of another actor with a bad LD signature", []any{create(map[string]any{"signature": signature})}, true, false},
		{"two elements", []any{create(nil), create(nil)}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newLDForwardEnv(t)
			if !tc.forwarded {
				key, err := activitypub.NewPrivateKey(ldFwdVictimKeyID, env.attackerPriv)
				require.NoError(t, err)
				env.attackerKey = key
			}
			body, err := json.Marshal(tc.body)
			require.NoError(t, err)
			env.forward(t, body)
			assert.Equal(t, tc.want, env.noteByURI(t, noteURI) != nil)
		})
	}
}
