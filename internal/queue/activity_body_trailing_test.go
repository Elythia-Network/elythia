package queue

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue/driver"
)

// decodeDeliverWithEncodingJSON / decodeInboxWithEncodingJSON are the readers
// before #4274: the whole payload through json.Unmarshal.
func decodeDeliverWithEncodingJSON(b []byte) (DeliverPayload, error) {
	var p DeliverPayload
	w := deliverPayloadWireIn{deliverPayloadPlain: (*deliverPayloadPlain)(&p)}
	if err := json.Unmarshal(b, &w); err != nil {
		return DeliverPayload{}, err
	}
	body, err := activityBodyWire{Body: w.Body, BodyEscaped: w.BodyEscaped, BodyText: w.BodyText}.decode()
	if err != nil {
		return DeliverPayload{}, err
	}
	p.Body = body
	return p, nil
}

func decodeInboxWithEncodingJSON(b []byte) (InboxPayload, error) {
	var p InboxPayload
	w := inboxPayloadWireIn{inboxPayloadPlain: (*inboxPayloadPlain)(&p)}
	if err := json.Unmarshal(b, &w); err != nil {
		return InboxPayload{}, err
	}
	body, err := activityBodyWire{Body: w.Body, BodyEscaped: w.BodyEscaped, BodyText: w.BodyText}.decode()
	if err != nil {
		return InboxPayload{}, err
	}
	p.Body = body
	return p, nil
}

// trailingTestBodies are activities that take every wire shape.
var trailingTestBodies = map[string][]byte{
	"verbatim":       []byte(`{"type":"Create","object":{"content":"今日は\"晴れ\"\\です","tag":[{"name":"#a"}]}}`),
	"html (escaped)": []byte(`{"type":"Create","object":{"content":"<p>a & b</p>"}}`),
	"spaced (text)":  []byte(`{ "type": "Create" }`),
	"not json":       []byte("\xff\xfe"),
	"nil":            nil,
	"empty":          {},
	"too deep":       []byte(strings.Repeat(`{"a":`, driver.MaxVerbatimJSONDepth+1) + `1` + strings.Repeat(`}`, driver.MaxVerbatimJSONDepth+1)),
}

// **本文を読み直さない読み方でも、encoding/json で読んだときと同じ payload に
// なること** (#4274)。今の書き方 (#3614)、以前の書き方 (base64)、同じ key が頭にも
// ある payload のどれでも。
func TestActivityBody_TrailingBodyReadsLikeEncodingJSON(t *testing.T) {
	escaped := string(driver.EscapeJSONHTML([]byte(`{"from":"<escaped>"}`)))
	for name, body := range trailingTestBodies {
		dp := DeliverPayload{Inbox: "https://remote.example/inbox?a=1&b=<x>", Body: body, KeyID: "k", SignerUserID: "u1", NotAfter: 1, Digest: "SHA-256=x", IsSharedInbox: true}
		ip := InboxPayload{Body: body, Host: "remote.example", Method: "POST", Path: "/inbox", Headers: map[string]string{"Signature": `keyId="k"`}}
		compactDeliver, err := dp.MarshalCompactJSON()
		require.NoError(t, err)
		compactInbox, err := ip.MarshalCompactJSON()
		require.NoError(t, err)
		for wire, b := range map[string][]byte{
			"compact":           compactDeliver,
			"before 3614":       pre3614DeliverJSON(t, dp),
			"inbox compact":     compactInbox,
			"inbox before 3614": pre3614InboxJSON(t, ip),
		} {
			assertReadsLikeEncodingJSON(t, name+"/"+wire, b)
		}
	}
	for name, raw := range map[string]string{
		"body string in head":        `{"inbox":"x","body":"eyJhIjoxfQ==","body":{"a":2}}`,
		"text in head":               `{"inbox":"x","bodyText":"{\"a\":1}","body":{"a":2}}`,
		"escaped in head":            `{"inbox":"x","bodyEscaped":` + escaped + `,"body":{"a":2}}`,
		"body in head, escaped last": `{"inbox":"x","body":{"a":2},"bodyEscaped":` + escaped + `}`,
		"body only":                  `{"body":{"a":2}}`,
		"case-folded key in head":    `{"Inbox":"x","body":{"a":2}}`,
	} {
		assertReadsLikeEncodingJSON(t, name, []byte(raw))
	}
}

func assertReadsLikeEncodingJSON(t *testing.T, name string, b []byte) {
	t.Helper()
	want, wantErr := decodeDeliverWithEncodingJSON(b)
	got, err := DecodeDeliverPayload(b)
	if assert.Equal(t, wantErr == nil, err == nil, "%s: deliver error %v, encoding/json %v", name, err, wantErr) {
		assert.Equal(t, want, got, "%s: deliver", name)
	}
	wantIn, wantErr := decodeInboxWithEncodingJSON(b)
	gotIn, err := DecodeInboxPayload(b)
	if assert.Equal(t, wantErr == nil, err == nil, "%s: inbox error %v, encoding/json %v", name, err, wantErr) {
		assert.Equal(t, wantIn, gotIn, "%s: inbox", name)
	}
}

// **本文は検査しない** (#4274)。括弧の対応が取れていれば、文法の壊れた本文も
// そのまま返す (配送は本文をそのまま送り、受信は NormalizeActivity が読む)。
// encoding/json に読ませると失敗する形で、読み直していないことを確かめる。
func TestActivityBody_TrailingBodyIsNotValidated(t *testing.T) {
	raw := []byte(`{"inbox":"https://remote.example/inbox","body":{"a":}}`)
	_, err := decodeDeliverWithEncodingJSON(raw)
	require.Error(t, err, "encoding/json rejects the body")

	got, err := DecodeDeliverPayload(raw)
	require.NoError(t, err)
	assert.Equal(t, "https://remote.example/inbox", got.Inbox)
	assert.Equal(t, `{"a":}`, string(got.Body))

	gotIn, err := DecodeInboxPayload([]byte(`{"method":"POST","bodyEscaped":{"a":"\u003c",}}`))
	require.NoError(t, err)
	assert.Equal(t, `{"a":"<",}`, string(gotIn.Body))
}

// **途中で切れた payload は、今までどおり decode の失敗になる** (processor は
// 再試行せずに捨てる)。どこで切れても、encoding/json と同じく失敗すること。
func TestActivityBody_TruncatedPayloadFailsAsBefore(t *testing.T) {
	for name, body := range map[string][]byte{"verbatim": trailingTestBodies["verbatim"], "html": trailingTestBodies["html (escaped)"]} {
		full, err := DeliverPayload{Inbox: "https://remote.example/inbox", Body: body, KeyID: "k"}.MarshalCompactJSON()
		require.NoError(t, err)
		inbox, err := InboxPayload{Body: body, Method: "POST"}.MarshalCompactJSON()
		require.NoError(t, err)
		for i := 1; i < len(full); i++ {
			_, err := DecodeDeliverPayload(full[:i])
			assert.Error(t, err, "%s: deliver cut at %d: %q", name, i, full[:i])
		}
		for i := 1; i < len(inbox); i++ {
			_, err := DecodeInboxPayload(inbox[:i])
			assert.Error(t, err, "%s: inbox cut at %d: %q", name, i, inbox[:i])
		}
	}
}

// 本文の後ろに別の欄が続く payload (今の書き手は書かない) も、encoding/json で
// 読み、後ろの欄を落とさない。
func TestActivityBody_MemberAfterTheBodyIsRead(t *testing.T) {
	got, err := DecodeDeliverPayload([]byte(`{"body":{"a":1},"inbox":"https://remote.example/inbox","notAfter":5}`))
	require.NoError(t, err)
	assert.Equal(t, "https://remote.example/inbox", got.Inbox)
	assert.Equal(t, int64(5), got.NotAfter)
	assert.Equal(t, `{"a":1}`, string(got.Body))
}
