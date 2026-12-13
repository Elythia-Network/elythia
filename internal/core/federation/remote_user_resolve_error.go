package federation

import (
	"errors"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/safehttp"
)

// IsPermanentRemoteUserResolveError reports whether an error returned by
// RemoteUserResolver.ResolveByUsernameHost will come back unchanged when the
// same acct is resolved again, so a queued job should not retry it.
//
// Permanent: a 4xx answer other than 408 / 429 (from WebFinger or from the
// actor fetch), a WebFinger answer that is not JSON or has no ActivityPub self
// link, a host that cannot be put into a URL, a host this instance does not
// federate with, an address in a private network, a response over the size
// limit, an actor document that is not a valid remote actor, a self link
// pointing at a local user that does not exist.
//
// Everything else (network errors, timeouts, 5xx, 408, 429, and errors not
// listed above) is transient. nil is not permanent.
//
// 分からない失敗は再試行する側に倒す。再試行の回数はキューの側で上限があるので、
// 一時的な失敗を恒久的と取り違えて行を落とすより安い。
func IsPermanentRemoteUserResolveError(err error) bool {
	if err == nil {
		return false
	}
	var wf *activitypub.WebFingerStatusError
	if errors.As(err, &wf) {
		return isPermanentHTTPStatus(wf.StatusCode)
	}
	var se *activitypub.StatusError
	if errors.As(err, &se) {
		return isPermanentHTTPStatus(se.StatusCode)
	}
	switch {
	case errors.Is(err, activitypub.ErrWebFingerNoSelfLink),
		errors.Is(err, activitypub.ErrWebFingerInvalidHost),
		errors.Is(err, activitypub.ErrWebFingerInvalidResponse),
		errors.Is(err, safehttp.ErrSSRFBlocked),
		errors.Is(err, safehttp.ErrResponseTooLarge),
		errors.Is(err, activitypub.ErrInvalidAPContentType),
		errors.Is(err, ErrRemoteUserHostNotAllowed),
		errors.Is(err, ErrLocalUserNotFound),
		errors.Is(err, ErrHostNotAllowed),
		errors.Is(err, ErrInvalidActor),
		errors.Is(err, ErrObjectHostMismatch),
		errors.Is(err, ErrResolveFragment):
		return true
	}
	return false
}

// isPermanentHTTPStatus mirrors upstream StatusError.isRetryable: a client
// error is final unless it is 408 or 429.
func isPermanentHTTPStatus(code int) bool {
	return code >= 400 && code < 500 && code != 408 && code != 429
}
