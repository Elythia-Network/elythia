package federrlog

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/activitypub"
)

// 受付の拒否は、activitypub の sentinel ごとに理由を分ける (#4419)。
func TestAdmissionReason(t *testing.T) {
	cases := map[error]string{
		activitypub.ErrInboxRequestTargetUnsigned: ReasonHeaderUnsigned,
		activitypub.ErrInboxDateUnsigned:          ReasonHeaderUnsigned,
		activitypub.ErrInboxHostUnsigned:          ReasonHeaderUnsigned,
		activitypub.ErrInboxDigestUnsigned:        ReasonHeaderUnsigned,
		activitypub.ErrInboxHostMismatch:          ReasonHostHeaderMismatch,
		activitypub.ErrInboxDigestMissing:         ReasonDigestMissing,
		activitypub.ErrInboxDigestMalformed:       ReasonDigestInvalid,
		activitypub.ErrInboxDigestAlgo:            ReasonDigestInvalid,
		activitypub.ErrInboxDigestMismatch:        ReasonDigestMismatch,
		activitypub.ErrInboxDateSkew:              ReasonDateSkew,
		// (created) のずれと (expires) の期限切れも時刻の問題 (#4438)。
		activitypub.ErrInboxCreatedSkew:      ReasonDateSkew,
		activitypub.ErrInboxSignatureExpired: ReasonDateSkew,
		// パラメータの無い (created) / (expires) は署名の読めない形。
		activitypub.ErrInboxSignatureTimeMissing: ReasonSignatureMalformed,
		errors.New("missing signature header"):   ReasonSignatureMalformed,
	}
	for err, want := range cases {
		assert.Equal(t, want, AdmissionReason(err), err.Error())
		assert.Equal(t, want, AdmissionReason(fmt.Errorf("wrapped: %w", err)), "包まれていても同じ")
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// 応答の無い失敗は、タイムアウトとそれ以外の接続の失敗に分ける。
func TestTransportReason(t *testing.T) {
	assert.Equal(t, ReasonTimeout, TransportReason(fmt.Errorf("post: %w", context.DeadlineExceeded)))
	assert.Equal(t, ReasonTimeout, TransportReason(&net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}}))
	assert.Equal(t, ReasonTimeout, TransportReason(errors.New(`Post "https://remote.example/inbox": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`)))
	assert.Equal(t, ReasonConnectionFailed, TransportReason(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}))
	assert.Equal(t, ReasonConnectionFailed, TransportReason(errors.New("x509: certificate signed by unknown authority")))
}

// 404・410・429 と成功は記録しない。
func TestStatusReason(t *testing.T) {
	cases := map[int]string{
		200: "", 202: "", 301: "",
		401: ReasonUnauthorized, 403: ReasonForbidden,
		404: "", 410: "", 429: "",
		400: ReasonClientError, 422: ReasonClientError,
		500: ReasonServerError, 502: ReasonServerError, 0: "",
	}
	for status, want := range cases {
		assert.Equal(t, want, StatusReason(status), status)
	}
}

// keyId からは、fragment を外した actor の URI と、正規化したホストを読む。
func TestFromKeyID(t *testing.T) {
	uri, host := FromKeyID("https://Remote.Example:443/users/alice#main-key")
	assert.Equal(t, "https://Remote.Example:443/users/alice", uri)
	assert.Equal(t, "remote.example", host)
	uri, host = FromKeyID("https://remote.example:8443/users/alice#main-key")
	assert.Equal(t, "https://remote.example:8443/users/alice", uri)
	assert.Equal(t, "remote.example:8443", host)
	uri, host = FromKeyID("")
	assert.Empty(t, uri)
	assert.Empty(t, host)
	_, host = FromKeyID("not a url")
	assert.Empty(t, host)
	assert.Empty(t, HostOf("://bad"))
	// 末尾のドットは外す (管理 API の host の絞り込みと揃える)。
	assert.Equal(t, "remote.example", HostOf("https://Remote.Example./users/a"))
	assert.Equal(t, "remote.example:8443", HostOf("https://remote.example.:8443/users/a"))
}

// 一覧は重ならず、API の絞り込みの検証に使える。
func TestReasonsAndDirectionsAreUnique(t *testing.T) {
	for name, list := range map[string][]string{"reasons": Reasons(), "directions": Directions()} {
		seen := map[string]bool{}
		for _, v := range list {
			assert.False(t, seen[v], "%s: %s が重複", name, v)
			seen[v] = true
		}
	}
	assert.Len(t, Reasons(), 28)
	assert.Len(t, Directions(), 3)
}

// 相手の応答の status を読み、404・410 だけを消えた相手とする (#4419)。
func TestHTTPStatusOfAndIsGone(t *testing.T) {
	gone := fmt.Errorf("fetch actor: %w", &activitypub.StatusError{StatusCode: 410, Status: "410 Gone"})
	assert.Equal(t, 410, HTTPStatusOf(gone))
	assert.True(t, IsGone(gone))
	assert.True(t, IsGone(&activitypub.StatusError{StatusCode: 404}))
	assert.False(t, IsGone(&activitypub.StatusError{StatusCode: 500}))
	assert.False(t, IsGone(errors.New("dial tcp: refused")))
	assert.Zero(t, HTTPStatusOf(errors.New("x")))
}
