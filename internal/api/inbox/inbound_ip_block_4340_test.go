package inbox

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeIPBlocker struct {
	blocked map[string]bool
	asked   []string
	logged  []string
}

func (f *fakeIPBlocker) Blocked(ip string) bool {
	f.asked = append(f.asked, ip)
	return f.blocked[ip]
}

func (f *fakeIPBlocker) LogBlocked(ip, claimedHost string) {
	f.logged = append(f.logged, ip+" "+claimedHost)
}

// countingBody counts the reads of the request body.
type countingBody struct {
	*bytes.Reader
	reads int
}

func (b *countingBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (b *countingBody) Close() error { return nil }

// 止める IP からの受信は、本文を読む前に 403 で断り、ジョブに積まない。ログには署名の
// keyId の申告のホストを残す (#4340)。
func TestInbox_RefusesBlockedIPBeforeReadingBody(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq
	blocker := &fakeIPBlocker{blocked: map[string]bool{"2001:db8::1": true}}
	h.SetInboundIPBlocker(blocker)

	raw := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	body := &countingBody{Reader: bytes.NewReader(raw)}
	req := httptest.NewRequest(http.MethodPost, "https://example.com/inbox", nil)
	req.Body = body
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(raw), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"
	// 大文字とゼロの揃っていない IPv6 も、正規化してから照合する。
	req.RemoteAddr = "[2001:DB8::0001]:44321"
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Zero(t, body.reads, "止める IP からの本文を読んだ")
	assert.Empty(t, enq.calls)
	assert.Equal(t, []string{"2001:db8::1 remote.example"}, blocker.logged)
}

// 一覧に当たらない IP からの受信は、これまでどおり受け付ける (#4340)。
func TestInbox_AcceptsUnblockedIP(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	h, _, _ := newHandler(t, pub)
	enq := &recordingEnqueuer{}
	h.enqueuer = enq
	blocker := &fakeIPBlocker{blocked: map[string]bool{"203.0.113.7": true}}
	h.SetInboundIPBlocker(blocker)

	raw := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)
	c, rec := newPost(t, raw)
	req := c.Request()
	require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(raw), []string{"(request-target)", "date", "host", "digest"}))
	req.Host = "example.com"
	req.RemoteAddr = "198.51.100.9:1234"

	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Len(t, enq.calls, 1)
	assert.Equal(t, []string{"198.51.100.9"}, blocker.asked)
	assert.Empty(t, blocker.logged)
}
