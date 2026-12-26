package signin_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/api/signin"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// failingListSK fails listing the keys like a database outage.
type failingListSK struct{ *inMemorySK }

func (failingListSK) ListByUser(string) ([]*model.UserSecurityKey, error) { return nil, errDB4577 }

// A key list that could not be read is not "no keys": the passkey user would
// get a 403 and a failed login on record for a valid key (#4577).
func TestSignin_KeyListDBFailureIs500(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		handler    func(*signin.Handler) func(*echo.Context) error
	}{
		{"signin", `{"username":"alice","password":"pass"}`, func(h *signin.Handler) func(*echo.Context) error { return h.Signin }},
		{"signin-flow", `{"username":"alice","password":"pass"}`, func(h *signin.Handler) func(*echo.Context) error { return h.SigninFlow }},
		{"signin-flow with a credential", `{"username":"alice","password":"pass","credential":{"id":"x"}}`, func(h *signin.Handler) func(*echo.Context) error { return h.SigninFlow }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, _, _ := setupPasskeySignin(t, func(s *inMemorySK) repository.UserSecurityKeyRepository { return failingListSK{s} })
			records := newRecordingSigninRepo()
			gen, err := id.NewGenerator("aidx")
			require.NoError(t, err)
			h.SetSigninRepo(records, gen)

			rec := doPost(tt.handler(h), tt.body)
			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			records.assertNoSigninRecorded(t)
		})
	}
}

// The legacy /signin names the passkey step only for users who have a key.
func TestSignin_NextStepFollowsKeyList(t *testing.T) {
	h, _, _ := setupPasskeySignin(t, nil)
	rec := doPost(h.Signin, `{"username":"alice","password":"pass"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"finished":false,"next":"passkey"}`, rec.Body.String())
}
