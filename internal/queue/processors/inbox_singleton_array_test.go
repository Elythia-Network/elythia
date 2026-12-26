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
	create := func(actor string, extra map[string]any) map[string]any {
		doc := map[string]any{
			"@context": "https://www.w3.org/ns/activitystreams",
			"id":       noteURI + "/activity",
			"type":     "Create",
			"actor":    actor,
			"object": map[string]any{
				"id": noteURI, "type": "Note", "attributedTo": actor, "content": "hello",
				"to": []any{"https://www.w3.org/ns/activitystreams#Public"},
			},
		}
		for k, v := range extra {
			doc[k] = v
		}
		return doc
	}
	signature := map[string]any{"type": "RsaSignature2017", "creator": ldFwdVictimKeyID, "signatureValue": "AAAA"}
	otherID := map[string]any{"id": "https://evil.example/activities/1"}
	for _, tc := range []struct {
		name string
		body any
		want bool
	}{
		{"wrapped", []any{create(ldFwdVictimURI, nil)}, true},
		{"wrapped with an LD signature", []any{create(ldFwdVictimURI, map[string]any{"signature": signature})}, true},
		{"wrapped with an LD signature and a graph", []any{create(ldFwdVictimURI, map[string]any{"signature": signature, "@graph": []any{}})}, false},
		{"wrapped activity of another actor", []any{create(ldFwdAttackerURI, otherID)}, false},
		{"wrapped activity of another actor with a bad LD signature", []any{create(ldFwdAttackerURI, map[string]any{"id": otherID["id"], "signature": signature})}, false},
		{"two elements", []any{create(ldFwdVictimURI, nil), create(ldFwdVictimURI, nil)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newLDForwardEnv(t)
			// HTTP 署名者を、取り込み済みの bob にする。
			key, err := activitypub.NewPrivateKey(ldFwdVictimKeyID, env.attackerPriv)
			require.NoError(t, err)
			env.attackerKey = key
			body, err := json.Marshal(tc.body)
			require.NoError(t, err)
			env.forward(t, body)
			assert.Equal(t, tc.want, env.noteByURI(t, noteURI) != nil)
		})
	}
}
