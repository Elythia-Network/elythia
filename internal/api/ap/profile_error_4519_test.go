package ap

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errProfileDBDown = errors.New("profile read failed")

// A local user whose profile cannot be read is not served as a Person without
// its profile: the actor, the follow collections, ap/get and ap/show answer 500
// (#4519).
func TestProfileReadError_IsServerError(t *testing.T) {
	t.Run("actor by id", func(t *testing.T) {
		h, users, _, keypairs := newHandler(t)
		users.Users["u1"] = &model.User{ID: "u1", Username: "alice", UsernameLower: "alice"}
		keypairs.items["u1"] = &model.UserKeypair{UserID: "u1", PublicKey: "PEM"}
		users.FindProfileErr = errProfileDBDown
		c, rec := newReq(t, "id", "u1")
		require.NoError(t, h.User(c))
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
	t.Run("actor by acct", func(t *testing.T) {
		h, users, _, keypairs := newHandler(t)
		users.Users["u1"] = &model.User{ID: "u1", Username: "alice", UsernameLower: "alice"}
		keypairs.items["u1"] = &model.UserKeypair{UserID: "u1", PublicKey: "PEM"}
		users.FindProfileErr = errProfileDBDown
		c, rec := newAcctReq(t, "application/activity+json", "alice")
		require.NoError(t, h.UserByAcct(c))
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
	for name, pick := range map[string]func(*Handler) func(*echo.Context) error{
		"followers": func(h *Handler) func(*echo.Context) error { return h.Followers },
		"following": func(h *Handler) func(*echo.Context) error { return h.Following },
	} {
		t.Run(name, func(t *testing.T) {
			h, users, _ := newHandlerWithFollowing(t)
			users.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
			users.FindProfileErr = errProfileDBDown
			c, rec := newReq(t, "id", "u1")
			require.NoError(t, pick(h)(c))
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
		})
	}
	for name, pick := range map[string]func(*Handler) func(*echo.Context) error{
		"ap/get":  func(h *Handler) func(*echo.Context) error { return h.APIGet },
		"ap/show": func(h *Handler) func(*echo.Context) error { return h.APIShow },
	} {
		t.Run(name, func(t *testing.T) {
			h, users, _, keypairs := newHandler(t)
			users.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
			keypairs.items["u1"] = &model.UserKeypair{UserID: "u1", PublicKey: "PEM"}
			users.FindProfileErr = errProfileDBDown
			rec := postJSON(pick(h), `{"uri":"https://example.com/users/u1"}`)
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
			assert.Equal(t, "INTERNAL_ERROR", apiErrorCode(t, rec.Body.Bytes()))
		})
	}
}

// Without a profile row the same requests keep their previous answers (#4519).
func TestProfileMissing_KeepsPreviousAnswers(t *testing.T) {
	t.Run("actor", func(t *testing.T) {
		h, users, _, keypairs := newHandler(t)
		users.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
		keypairs.items["u1"] = &model.UserKeypair{UserID: "u1", PublicKey: "PEM"}
		c, rec := newReq(t, "id", "u1")
		require.NoError(t, h.User(c))
		assert.Equal(t, http.StatusOK, rec.Code)
	})
	for name, pick := range map[string]func(*Handler) func(*echo.Context) error{
		"ap/get":  func(h *Handler) func(*echo.Context) error { return h.APIGet },
		"ap/show": func(h *Handler) func(*echo.Context) error { return h.APIShow },
	} {
		t.Run(name, func(t *testing.T) {
			h, users, _, keypairs := newHandler(t)
			users.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
			keypairs.items["u1"] = &model.UserKeypair{UserID: "u1", PublicKey: "PEM"}
			rec := postJSON(pick(h), `{"uri":"https://example.com/users/u1"}`)
			assert.Equal(t, http.StatusOK, rec.Code)
		})
	}
}

// ap/show answers a hidden local user with NO_SUCH_OBJECT even while its profile
// cannot be read, so the failure does not tell whether the user exists (#4519).
func TestAPShow_HiddenUserWithProfileReadErrorIsNoSuchObject(t *testing.T) {
	h, users, _, _ := newHandler(t)
	users.Users["u1"] = &model.User{ID: "u1", Username: "alice", IsSuspended: true}
	users.FindProfileErr = errProfileDBDown
	rec := postJSON(h.APIShow, `{"uri":"https://example.com/users/u1"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "NO_SUCH_OBJECT", apiErrorCode(t, rec.Body.Bytes()))
}
