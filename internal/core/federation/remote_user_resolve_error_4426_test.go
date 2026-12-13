package federation

import (
	"errors"
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/safehttp"
	"github.com/stretchr/testify/assert"
)

func TestIsPermanentRemoteUserResolveError(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("webfinger lookup: %w", err) }
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"webfinger 404", wrap(&activitypub.WebFingerStatusError{StatusCode: 404}), true},
		{"webfinger 410", wrap(&activitypub.WebFingerStatusError{StatusCode: 410}), true},
		{"webfinger 408", wrap(&activitypub.WebFingerStatusError{StatusCode: 408}), false},
		{"webfinger 429", wrap(&activitypub.WebFingerStatusError{StatusCode: 429}), false},
		{"webfinger 503", wrap(&activitypub.WebFingerStatusError{StatusCode: 503}), false},
		{"actor 403", &activitypub.StatusError{StatusCode: 403, Status: "403 Forbidden"}, true},
		{"actor 502", &activitypub.StatusError{StatusCode: 502, Status: "502 Bad Gateway"}, false},
		{"actor 429", &activitypub.StatusError{StatusCode: 429, Status: "429 Too Many Requests"}, false},
		{"no self link", wrap(activitypub.ErrWebFingerNoSelfLink), true},
		{"invalid host", wrap(activitypub.ErrWebFingerInvalidHost), true},
		{"content type", activitypub.ErrInvalidAPContentType, true},
		{"host not allowed (resolver)", ErrRemoteUserHostNotAllowed, true},
		{"host not allowed (fetch)", ErrHostNotAllowed, true},
		{"webfinger not json", wrap(fmt.Errorf("%w: %w", activitypub.ErrWebFingerInvalidResponse, errors.New("invalid character '<'"))), true},
		{"private network", fmt.Errorf("dial: %w", safehttp.ErrSSRFBlocked), true},
		{"too large", fmt.Errorf("read: %w", safehttp.ErrResponseTooLarge), true},
		{"local user not found", ErrLocalUserNotFound, true},
		{"invalid actor", fmt.Errorf("resolve: %w", ErrInvalidActor), true},
		{"local actor", ErrLocalActor, true},
		{"object host mismatch", ErrObjectHostMismatch, true},
		{"fragment", ErrResolveFragment, true},
		{"network", wrap(errors.New("dial tcp: connection refused")), false},
		{"join timeout", ErrResolveJoinTimeout, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsPermanentRemoteUserResolveError(tt.err))
		})
	}
}
