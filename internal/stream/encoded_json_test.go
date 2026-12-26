package stream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// An EncodedJSON body is sent in the same bytes json.Marshal would produce for
// it, whatever the client chose as the channel id, and is not scanned again.
func TestChannelContext_SendEncodedJSON(t *testing.T) {
	encoded, err := json.Marshal(map[string]any{"text": "a<b>&\u2028日本語\"\\\n", "n": 1.5, "list": []any{nil, true}})
	require.NoError(t, err)
	tests := []struct {
		name string
		id   string
		body EncodedJSON
		want any
	}{
		{"object", "abc", encoded, json.RawMessage(encoded)},
		{"id that needs escaping", "\"<\\\u2029\xff", encoded, json.RawMessage(encoded)},
		{"nil", "abc", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := newFakeConn()
			conn := NewConnection("c1", &model.User{ID: "alice"}, fc)
			go conn.Start()
			defer conn.Close()
			ctx := &channelContext{dispatcher: NewDispatcher(conn, NewRegistry(), nil), id: tt.id}

			require.NoError(t, ctx.Send("note", tt.body))
			require.Eventually(t, func() bool { return fc.writeCount() == 1 }, 5*time.Second, time.Millisecond)
			want, err := json.Marshal(map[string]any{
				"type": "channel",
				"body": map[string]any{"id": tt.id, "type": "note", "body": tt.want},
			})
			require.NoError(t, err)
			assert.Equal(t, string(want), string(fc.writeAt(0)))
		})
	}
}

// Marshalling an EncodedJSON elsewhere behaves like json.RawMessage.
func TestEncodedJSON_MarshalJSON(t *testing.T) {
	out, err := json.Marshal(map[string]any{"a": EncodedJSON(`{"b":1}`), "c": EncodedJSON(nil)})
	require.NoError(t, err)
	assert.JSONEq(t, `{"a":{"b":1},"c":null}`, string(out))
	_, err = json.Marshal(EncodedJSON(`{`))
	assert.Error(t, err)
}

// An encoded body is copied as it is. The proof that it is not scanned again
// is that bytes the marshaller would reject go through.
func TestChannelContext_SendEncodedJSONIsNotScanned(t *testing.T) {
	conn := NewConnection("c1", nil, newFakeConn())
	ctx := &channelContext{dispatcher: NewDispatcher(conn, NewRegistry(), nil), id: "abc"}
	require.NoError(t, ctx.Send("note", EncodedJSON(`{`)))
	assert.Equal(t, `{"body":{"body":{,"id":"abc","type":"note"},"type":"channel"}`, string(<-conn.send))
	assert.Error(t, ctx.Send("note", json.RawMessage(`{`)))
}
