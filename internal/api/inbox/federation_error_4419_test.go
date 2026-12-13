package inbox

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type recordingErrorLog struct {
	mu      sync.Mutex
	entries []federrlog.Entry
}

func (r *recordingErrorLog) Record(e federrlog.Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, e)
}

// 受付で断った受信は、keyId から読んだ相手 (確かめていない申告) と理由で残す。
// 個人の inbox 宛てなら持ち主も残す (#4419)。
func TestInbox_RecordsRejectedDeliveries(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	cases := map[string]struct {
		body    []byte
		prepare func(req *http.Request) []string
		sign    func(req *http.Request, names []string)
		want    string
		wantErr bool
	}{
		"digest mismatch": {
			body: []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/eve"}`),
			want: federrlog.ReasonDigestMismatch, wantErr: true,
		},
		"date skew": {
			sign: func(req *http.Request, names []string) {
				req.Header.Set("Date", time.Now().Add(-2*time.Hour).UTC().Format(http.TimeFormat))
				require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(body), names))
				req.Header.Set("Date", time.Now().Add(-2*time.Hour).UTC().Format(http.TimeFormat))
			},
			want: federrlog.ReasonDateSkew, wantErr: true,
		},
		"no actor": {
			body: []byte(`{"type":"Create","object":{"id":"https://remote.example/notes/1","type":"Note"}}`),
			want: federrlog.ReasonNoActor,
		},
		"too many signed headers": {
			prepare: func(req *http.Request) []string {
				names := []string{"(request-target)", "date", "host", "digest"}
				for i := 0; i <= maxSignedExtraHeaders; i++ {
					name := fmt.Sprintf("x-extra-%02d", i)
					names = append(names, name)
					req.Header.Set(name, "v")
				}
				return names
			},
			want: federrlog.ReasonSignedHeadersTooLarge,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h, users, _ := newHandler(t, pub)
			users.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
			h.SetUserRepo(users)
			// path の宛先を受付が確かめ、参照のキャッシュに載せる。
			h.SetLocalFederationObserver(&localFederationObserverStub{available: true})
			h.expectedHost = "example.com"
			enq := &recordingEnqueuer{}
			h.enqueuer = enq
			log := &recordingErrorLog{}
			h.SetFederationErrorRecorder(log)

			sent := body
			if tc.body != nil {
				sent = tc.body
			}
			c, rec := newPost(t, sent)
			c.SetPathValues(echo.PathValues{{Name: "id", Value: "bob"}})
			req := c.Request()
			names := []string{"(request-target)", "date", "host", "digest"}
			if tc.prepare != nil {
				names = tc.prepare(req)
			}
			// digest は常に元の body で取る (digest mismatch の場合だけ送る本文が違う)。
			signedBody := body
			if name == "no actor" {
				signedBody = sent
			}
			if tc.sign != nil {
				tc.sign(req, names)
			} else {
				require.NoError(t, activitypub.SignRequest(req, key, activitypub.SHA256Digest(signedBody), names))
			}
			req.Host = "example.com"

			require.NoError(t, h.Inbox(c))
			assert.NotEqual(t, http.StatusAccepted, rec.Code, "判定は変えていない")
			assert.Empty(t, enq.calls)
			require.Len(t, log.entries, 1)
			e := log.entries[0]
			assert.Equal(t, federrlog.DirectionInbound, e.Direction)
			assert.Equal(t, tc.want, e.Reason)
			assert.Equal(t, "remote.example", e.Host)
			assert.Equal(t, "https://remote.example/users/alice", e.ActorURI)
			assert.Equal(t, "bob", e.LocalUserID)
			assert.Empty(t, e.ActivityType, "本文は読まない")
			assert.False(t, e.Verified, "署名を確かめる前の申告")
			if tc.wantErr {
				assert.Error(t, e.Err)
			}
		})
	}
}

// 署名を読めない受信は、相手が分からないので残さない。通った受信も残さない。
func TestInbox_DoesNotRecordWithoutSignatureOrOnSuccess(t *testing.T) {
	priv, pub, err := activitypub.GenerateRSAKeypair()
	require.NoError(t, err)
	key, err := activitypub.NewPrivateKey("https://remote.example/users/alice#main-key", priv)
	require.NoError(t, err)
	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/alice","object":"https://example.com/users/bob"}`)

	h, _, _ := newHandler(t, pub)
	h.expectedHost = "example.com"
	h.enqueuer = &recordingEnqueuer{}
	log := &recordingErrorLog{}
	h.SetFederationErrorRecorder(log)

	c, rec := newPost(t, body)
	c.Request().Header.Set("Signature", "garbage")
	c.Request().Host = "example.com"
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	c, rec = newPost(t, body)
	require.NoError(t, activitypub.SignRequest(c.Request(), key, activitypub.SHA256Digest(body),
		[]string{"(request-target)", "date", "host", "digest"}))
	c.Request().Host = "example.com"
	require.NoError(t, h.Inbox(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)

	assert.Empty(t, log.entries)
}

type claimedHostBlocker struct{ blocked, disallowed string }

func (b claimedHostBlocker) IsBlocked(host string) bool { return host == b.blocked }
func (b claimedHostBlocker) IsAllowed(host string) bool { return host != b.disallowed }
func (b claimedHostBlocker) FederationDisabled() bool   { return false }

// countingUsers counts the user lookups the handler makes.
type countingUsers struct {
	*testutil.MockUserRepository
	lookups int
}

func (c *countingUsers) FindByID(id string) (*model.User, error) {
	c.lookups++
	return c.MockUserRepository.FindByID(id)
}

func (c *countingUsers) FindManyByIDs(ids []string) ([]*model.User, error) {
	c.lookups++
	return c.MockUserRepository.FindManyByIDs(ids)
}

// 連合しないホスト (ブロック・許可リストの外) と自ホストを名乗る受信は、受付で断っても
// 残さない。宛先の利用者は、受付が確かめた参照のキャッシュにあるときだけ残し、記録の
// ために DB は引かない (無認証の経路なので、引く回数を相手に押させない) (#4419)。
func TestInbox_RejectedRecordingSkipsExcludedHostsAndUnknownUsers(t *testing.T) {
	cases := map[string]struct {
		keyID    string
		blocker  claimedHostBlocker
		path     string
		observe  bool
		recorded bool
		wantUser string
	}{
		"blocked":                  {keyID: "https://blocked.example/users/a#k", blocker: claimedHostBlocker{blocked: "blocked.example"}},
		"outside the allowlist":    {keyID: "https://outside.example/users/a#k", blocker: claimedHostBlocker{disallowed: "outside.example"}},
		"self host":                {keyID: "https://Example.com/users/a#k"},
		"unknown user":             {keyID: "https://remote.example/users/a#k", path: "nobody", recorded: true},
		"remote user":              {keyID: "https://remote.example/users/a#k", path: "rbob", recorded: true},
		"local user not confirmed": {keyID: "https://remote.example/users/a#k", path: "bob", recorded: true},
		"local user confirmed":     {keyID: "https://remote.example/users/a#k", path: "bob", observe: true, recorded: true, wantUser: "bob"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h, mock, _ := newHandler(t, "")
			mock.Users["bob"] = &model.User{ID: "bob", FederationStatus: model.FederationStatusOn}
			remote := "remote.example"
			mock.Users["rbob"] = &model.User{ID: "rbob", Host: &remote}
			users := &countingUsers{MockUserRepository: mock}
			h.SetUserRepo(users)
			if tc.observe {
				h.SetLocalFederationObserver(&localFederationObserverStub{available: true})
			}
			h.hostBlocker = tc.blocker
			h.expectedHost = "example.com"
			h.enqueuer = &recordingEnqueuer{}
			log := &recordingErrorLog{}
			h.SetFederationErrorRecorder(log)

			c, rec := newPost(t, []byte(`{"type":"Follow"}`))
			if tc.path != "" {
				c.SetPathValues(echo.PathValues{{Name: "id", Value: tc.path}})
			}
			// headers が足りないので受付で断られる。
			c.Request().Header.Set("Signature", `keyId="`+tc.keyID+`",headers="date",signature="c2ln"`)
			c.Request().Host = "example.com"
			require.NoError(t, h.Inbox(c))
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			if !tc.observe {
				assert.Zero(t, users.lookups, "記録のために利用者を引いている")
			}
			if !tc.recorded {
				assert.Empty(t, log.entries)
				return
			}
			require.Len(t, log.entries, 1)
			assert.Equal(t, tc.wantUser, log.entries[0].LocalUserID)
		})
	}
}
