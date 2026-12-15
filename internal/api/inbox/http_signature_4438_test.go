package inbox

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federrlog"
)

// RFC 9421 の署名だけで送ってきた要求は、今までどおり 401 で断り、Signature-Input の
// keyid のホストで、理由 http_message_signature として残す (#4438)。どれだけの相手が
// この形で送ってくるかを数えるため。
func TestInbox_RecordsRFC9421OnlyDeliveries(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	h.expectedHost = "example.com"
	enq := &recordingEnqueuer{}
	h.enqueuer = enq
	log := &recordingErrorLog{}
	h.SetFederationErrorRecorder(log)

	c, rec := newPost(t, []byte(`{"type":"Follow","actor":"https://remote.example/users/alice"}`))
	req := c.Request()
	req.Header.Set("Signature-Input", `sig1=("@method" "@target-uri" "content-digest");created=1700000000;keyid="https://remote.example/users/alice#main-key";alg="rsa-v1_5-sha256"`)
	req.Header.Set("Signature", `sig1=:AAAA:`)
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, enq.calls)
	require.Len(t, log.entries, 1)
	e := log.entries[0]
	assert.Equal(t, federrlog.ReasonHTTPMessageSignature, e.Reason)
	assert.Equal(t, "remote.example", e.Host)
	assert.Equal(t, "https://remote.example/users/alice", e.ActorURI)
	assert.False(t, e.Verified)
}

// Signature-Input も無い読めない署名は、今までどおり残さない (相手が分からない)。
func TestInbox_DoesNotRecordUnreadableSignatureWithoutSignatureInput(t *testing.T) {
	_, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	h.expectedHost = "example.com"
	log := &recordingErrorLog{}
	h.SetFederationErrorRecorder(log)
	c, rec := newPost(t, []byte(`{}`))
	c.Request().Header.Set("Signature", `sig1=:AAAA:`)
	c.Request().Host = "example.com"
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, log.entries)
}

// 同じ名前のヘッダーが複数あれば、値を ", " でつないで worker へ運ぶ (#4438)。worker が
// 組み立てる署名の対象を、送り手が署名したものと同じにするため。Signature はつながない。
func TestCaptureSignatureHeaders_JoinsRepeatedHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/inbox", nil)
	req.Header.Add("Signature", `keyId="k",headers="(request-target) cache-control date",signature="s"`)
	req.Header.Add("Signature", `other`)
	req.Header.Add("Cache-Control", "max-age=60")
	req.Header.Add("Cache-Control", "must-revalidate")
	req.Header.Add("Date", "d1")
	req.Header.Add("Date", "d2")
	got, complete := captureSignatureHeaders(req)
	require.True(t, complete)
	assert.Equal(t, "max-age=60, must-revalidate", got["Cache-Control"])
	assert.Equal(t, "d1, d2", got["Date"])
	assert.Equal(t, `keyId="k",headers="(request-target) cache-control date",signature="s"`, got["Signature"])
}

// **署名済みの Date を 2 行に分けて送り直しても、ずれの検査はすり抜けられない (#4438)。**
// 署名の対象は値をつなぐので、2 行に分けても署名は合う。受付が最初の値 (`Tue` の
// ような読めない値) だけで時刻を見ると、読めない値は通すので、古い配送を期限なく
// 送り直せる。受付もつないだ値で時刻を見る。
func TestInbox_SplitDateDoesNotBypassTheSkewCheck(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	h.expectedHost = "example.com"
	enq := &recordingEnqueuer{}
	h.enqueuer = enq
	log := &recordingErrorLog{}
	h.SetFederationErrorRecorder(log)

	body := []byte(`{"id":"https://remote.example/follows/1","type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, body)
	req := c.Request()
	old := time.Now().Add(-2 * time.Hour).UTC().Format(http.TimeFormat) // "Tue, 15 Dec 2026 10:00:00 GMT"
	req.Header.Set("Date", old)
	req.Host = "example.com"
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), []string{"(request-target)", "date", "host", "digest"}))
	day, rest, ok := strings.Cut(old, ", ")
	require.True(t, ok)
	req.Header.Del("Date")
	req.Header.Add("Date", day)
	req.Header.Add("Date", rest)
	req.Host = "example.com"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "the split old Date passed the skew check")
	assert.Empty(t, enq.calls)
	require.Len(t, log.entries, 1)
	assert.Equal(t, federrlog.ReasonDateSkew, log.entries[0].Reason)
}
