package wellknown

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WebFinger must not answer a database failure with 404: the other server
// records that the user does not exist (#4577).
func TestWebfinger_DBFailureIs500(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	for _, target := range []string{
		"/.well-known/webfinger?resource=acct:alice@example.com",
		"/.well-known/webfinger?resource=https://example.com/users/u1",
	} {
		t.Run(target, func(t *testing.T) {
			h, repo := newHandler(t)
			c, rec := newReq(t, target)
			require.NoError(t, h.Webfinger(c))
			require.Equal(t, http.StatusNotFound, rec.Code)

			repo.FindErr = dbErr
			repo.FindByUsernameLowerFn = func(string, *string) (*model.User, error) { return nil, dbErr }
			c, rec = newReq(t, target)
			require.NoError(t, h.Webfinger(c))
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
			assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		})
	}
}
