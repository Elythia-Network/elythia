package activitypub

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWebFingerClient_LookupActorURI_TypedErrors checks that the failures a
// queued import uses to decide on a retry (#4426) come back as types, not as
// strings only.
func TestWebFingerClient_LookupActorURI_TypedErrors(t *testing.T) {
	t.Run("non-2xx status", func(t *testing.T) {
		c, _ := newTestWebFingerClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		_, err := c.LookupActorURI("alice", "example.com")
		var se *WebFingerStatusError
		require.True(t, errors.As(err, &se), "got %v", err)
		assert.Equal(t, http.StatusNotFound, se.StatusCode)
		assert.Equal(t, "webfinger: unexpected status 404", err.Error())
	})
	t.Run("no self link", func(t *testing.T) {
		c, _ := newTestWebFingerClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/jrd+json")
			fmt.Fprint(w, `{"subject":"acct:alice@example.com","links":[]}`)
		})
		_, err := c.LookupActorURI("alice", "example.com")
		assert.ErrorIs(t, err, ErrWebFingerNoSelfLink)
	})
	t.Run("not json", func(t *testing.T) {
		c, _ := newTestWebFingerClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html>not webfinger</html>`)
		})
		_, err := c.LookupActorURI("alice", "example.com")
		assert.ErrorIs(t, err, ErrWebFingerInvalidResponse)
	})
	t.Run("invalid host", func(t *testing.T) {
		c := NewWebFingerClient(nil, "test-agent")
		_, err := c.LookupActorURI("alice", "a.example/x")
		assert.ErrorIs(t, err, ErrWebFingerInvalidHost)
	})
}
