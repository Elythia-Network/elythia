// Package federrlog records failures of federation with remote servers
// (inbound deliveries, outbound deliveries and public key fetches) in the
// federation_error table, so that an administrator can trace them per remote
// server or actor later (#4419).
//
// 記録するのは失敗と、関係の無い投稿として捨てた受信 (#4433) だけで、本文とIPは残さない。404・410(相手が消えた)、送信の429、
// ブロックや配信停止による送信の見送りは記録しない(呼び出し側がそこで記録を呼ばない)。
// 記録は Buffer が、同じ(向き, ホスト, actor, こちらの利用者, 理由, verified)を1分
// ごとに1行にまとめて書くので、受信・送信の処理を待たせず、失敗も返さない。
package federrlog

import (
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
)

// Retention is how long a recorded failure is kept. The daily clean job
// deletes rows first seen before this.
const Retention = 7 * 24 * time.Hour

// Directions of a recorded failure.
const (
	// DirectionInbound is a delivery a remote server sent to us.
	DirectionInbound = "inbound"
	// DirectionOutbound is a delivery we sent to a remote server.
	DirectionOutbound = "outbound"
	// DirectionKeyFetch is a fetch of a remote actor's public key.
	DirectionKeyFetch = "key_fetch"
)

// Reasons of a recorded failure. They are part of the admin API
// (admin/federation/errors), so do not rename them.
const (
	// ReasonSignatureMalformed: the Signature header is missing or unreadable.
	ReasonSignatureMalformed = "signature_malformed"
	// ReasonHTTPMessageSignature: the request was signed only with RFC 9421 HTTP
	// Message Signatures (Signature-Input), which this server does not verify
	// (#4438). The host is the one the Signature-Input keyid names.
	ReasonHTTPMessageSignature = "http_message_signature"
	// ReasonHeaderUnsigned: (request-target), date, host or digest is not signed.
	ReasonHeaderUnsigned = "header_unsigned"
	// ReasonHostHeaderMismatch: the signed Host is not this server.
	ReasonHostHeaderMismatch = "host_header_mismatch"
	// ReasonDigestMissing: the Digest header is missing.
	ReasonDigestMissing = "digest_missing"
	// ReasonDigestInvalid: the Digest header is malformed or not SHA-256.
	ReasonDigestInvalid = "digest_invalid"
	// ReasonDigestMismatch: the Digest does not match the body.
	ReasonDigestMismatch = "digest_mismatch"
	// ReasonDateSkew: the signed Date, or a signed (created), is too far from
	// our clock, or a signed (expires) has passed (#4438).
	ReasonDateSkew = "date_skew"
	// ReasonSignedHeadersTooLarge: the headers needed to check the signature, or
	// the request target, are more or larger than the inbox carries to the
	// worker.
	ReasonSignedHeadersTooLarge = "signed_headers_too_large"
	// ReasonNoActor: the activity has no actor.
	ReasonNoActor = "no_actor"
	// ReasonKeyFetchFailed: the actor holding the key could not be fetched.
	ReasonKeyFetchFailed = "key_fetch_failed"
	// ReasonKeyIDHostMismatch: the key's id and the actor are on different hosts.
	ReasonKeyIDHostMismatch = "keyid_host_mismatch"
	// ReasonKeyNotFound: the actor has no key for the keyId.
	ReasonKeyNotFound = "key_not_found"
	// ReasonKeyUnreadable: the actor document's key has an unreadable shape.
	ReasonKeyUnreadable = "key_unreadable"
	// ReasonSignatureInvalid: the HTTP signature does not verify.
	ReasonSignatureInvalid = "signature_invalid"
	// ReasonActorMismatch: the signer is not the activity's actor and no
	// LD signature authenticates the actor.
	ReasonActorMismatch = "actor_mismatch"
	// ReasonActivityIDHostMismatch: the activity's id is not on the actor's host.
	ReasonActivityIDHostMismatch = "activity_id_host_mismatch"
	// ReasonInvalidActivity: the activity lacks a readable actor or id.
	ReasonInvalidActivity = "invalid_activity"
	// ReasonLDSignatureFailed: the LD signature does not verify, or its
	// JSON-LD context is forbidden.
	ReasonLDSignatureFailed = "ld_signature_failed"
	// ReasonProcessingFailed: the verified activity failed to be processed.
	ReasonProcessingFailed = "processing_failed"
	// ReasonUnrelatedNote: the verified Create or Announce carried a note not
	// related to this server, and was dropped (meta.rejectUnrelatedNotes,
	// #4433). It is not a failure of the remote server; it is recorded so an
	// administrator can see which servers send them.
	ReasonUnrelatedNote = "unrelated_note"
	// ReasonUnauthorized: the remote server answered 401.
	ReasonUnauthorized = "unauthorized"
	// ReasonForbidden: the remote server answered 403.
	ReasonForbidden = "forbidden"
	// ReasonClientError: the remote server answered another 4xx (not 404,
	// 410 or 429).
	ReasonClientError = "client_error"
	// ReasonEd25519Rejected: the remote server refused the Ed25519 signature
	// with a 4xx, and the delivery was resent signed with RSA.
	ReasonEd25519Rejected = "ed25519_rejected"
	// ReasonServerError: the remote server answered 5xx.
	ReasonServerError = "server_error"
	// ReasonTimeout: the request to the remote server timed out.
	ReasonTimeout = "timeout"
	// ReasonConnectionFailed: the request to the remote server failed before
	// a response (DNS, TCP, TLS).
	ReasonConnectionFailed = "connection_failed"
)

// Directions returns every direction, for validating the admin API's filter.
func Directions() []string {
	return []string{DirectionInbound, DirectionOutbound, DirectionKeyFetch}
}

// Reasons returns every reason, for validating the admin API's filter.
func Reasons() []string {
	return []string{
		ReasonSignatureMalformed, ReasonHTTPMessageSignature, ReasonHeaderUnsigned, ReasonHostHeaderMismatch,
		ReasonDigestMissing, ReasonDigestInvalid, ReasonDigestMismatch, ReasonDateSkew,
		ReasonSignedHeadersTooLarge, ReasonNoActor,
		ReasonKeyFetchFailed, ReasonKeyIDHostMismatch, ReasonKeyNotFound, ReasonKeyUnreadable,
		ReasonSignatureInvalid, ReasonActorMismatch, ReasonActivityIDHostMismatch,
		ReasonInvalidActivity, ReasonLDSignatureFailed, ReasonProcessingFailed, ReasonUnrelatedNote,
		ReasonUnauthorized, ReasonForbidden, ReasonClientError, ReasonEd25519Rejected,
		ReasonServerError, ReasonTimeout, ReasonConnectionFailed,
	}
}

// Entry is one failure to record. Direction, Host and Reason are required;
// the others are left empty (zero) when not known.
type Entry struct {
	Direction string
	// Host is the remote server.
	Host string
	// ActorURI is the remote actor, when known.
	ActorURI string
	// LocalUserID is the local user involved, when known.
	LocalUserID  string
	ActivityType string
	ActivityID   string
	Reason       string
	// HTTPStatus is the remote server's response status (0 when there was none).
	HTTPStatus int
	// Err is the cause. Only a short message of it is stored, with IP
	// addresses and control characters removed.
	Err error
	// Verified is whether Host and ActorURI were verified: they come from a
	// verified signature, or from a delivery or key fetch this server made.
	// When false they are what an unverified request claimed (the keyId of a
	// signature that did not verify), which anyone can forge; such a row does
	// not mean that remote server failed. LocalUserID is set on inbound
	// entries only for a local user that exists, and ActivityType and
	// ActivityID of inbound entries are read from the body the sender sent
	// (for a forwarded activity, what the forwarder sent), not verified.
	// Unverified entries have their own, smaller limit in Buffer.
	Verified bool
}

// Recorder records federation failures. It must not block or fail the
// caller; Buffer is the implementation.
type Recorder interface {
	Record(e Entry)
}

// FromKeyID returns the actor URI and the host a Signature's keyId claims
// (#4419). 署名を確かめる前の受信の失敗で、相手を示すためだけに使う。**認可には
// 使わない** — 相手の申告でしかない。読めなければ両方とも空。
func FromKeyID(keyID string) (actorURI, host string) {
	if keyID == "" {
		return "", ""
	}
	actorURI = activitypub.ResolveKeyURL(keyID)
	return actorURI, HostOf(actorURI)
}

// HostOf returns the host of an absolute URL in the form instance.host uses
// (lower-case punycode, default port dropped, no trailing dot), or "" when it
// has none.
func HostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	// 末尾のドットを外す (管理 API の host の絞り込み normalizeRequestHost と揃える)。
	if h := strings.TrimSuffix(u.Hostname(), "."); h != u.Hostname() {
		if h == "" {
			return ""
		}
		if p := u.Port(); p != "" {
			u.Host = net.JoinHostPort(h, p)
		} else {
			u.Host = h
		}
	}
	return idnhost.HostPort(u)
}

// AdmissionReason classifies an error of activitypub.VerifyInboxAdmission or
// activitypub.ParseSignatureHeader.
func AdmissionReason(err error) string {
	switch {
	case errors.Is(err, activitypub.ErrInboxRequestTargetUnsigned),
		errors.Is(err, activitypub.ErrInboxDateUnsigned),
		errors.Is(err, activitypub.ErrInboxHostUnsigned),
		errors.Is(err, activitypub.ErrInboxDigestUnsigned):
		return ReasonHeaderUnsigned
	case errors.Is(err, activitypub.ErrInboxHostMismatch):
		return ReasonHostHeaderMismatch
	case errors.Is(err, activitypub.ErrInboxDigestMissing):
		return ReasonDigestMissing
	case errors.Is(err, activitypub.ErrInboxDigestMalformed), errors.Is(err, activitypub.ErrInboxDigestAlgo):
		return ReasonDigestInvalid
	case errors.Is(err, activitypub.ErrInboxDigestMismatch):
		return ReasonDigestMismatch
	case errors.Is(err, activitypub.ErrInboxDateSkew),
		errors.Is(err, activitypub.ErrInboxCreatedSkew),
		errors.Is(err, activitypub.ErrInboxSignatureExpired):
		// (created) のずれと (expires) の期限切れも、署名の時刻の問題として同じ理由に
		// まとめる (#4438)。
		return ReasonDateSkew
	}
	return ReasonSignatureMalformed
}

// TransportReason classifies an error of a request that got no response.
func TransportReason(err error) string {
	// context.DeadlineExceeded も Timeout() を持つので、ここで読める。
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return ReasonTimeout
	}
	// http.Client のタイムアウトは net.Error を満たさない形で包まれることがある。
	if strings.Contains(err.Error(), "Client.Timeout exceeded") {
		return ReasonTimeout
	}
	return ReasonConnectionFailed
}

// HTTPStatusOf returns the status of the remote server's error response in
// err (an *activitypub.StatusError), or 0 when err has none.
func HTTPStatusOf(err error) int {
	var se *activitypub.StatusError
	if errors.As(err, &se) {
		return se.StatusCode
	}
	return 0
}

// IsGone reports whether err is the remote server's 404 or 410: the object is
// gone, which is not recorded (the same as for deliveries).
func IsGone(err error) bool {
	s := HTTPStatusOf(err)
	return s == 404 || s == 410
}

// StatusReason classifies a remote server's error status for an outbound
// delivery. It returns "" for the statuses not recorded: 2xx/3xx, 404 and 410
// (the target is gone) and 429 (rate limited; retried, not a failure of the
// delivery itself).
func StatusReason(status int) string {
	switch {
	case status == 401:
		return ReasonUnauthorized
	case status == 403:
		return ReasonForbidden
	case status == 404, status == 410, status == 429:
		return ""
	case status >= 400 && status < 500:
		return ReasonClientError
	case status >= 500:
		return ReasonServerError
	}
	return ""
}
