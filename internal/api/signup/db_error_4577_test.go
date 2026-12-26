package signup_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

type existsFailUsedUsernameRepo struct {
	*testutil.MockUsedUsernameRepository
}

func (existsFailUsedUsernameRepo) Exists(string) (bool, error) { return false, errDB4577 }

type findFailUserRepo struct {
	*testutil.MockUserRepository
}

func (findFailUserRepo) FindByUsernameLower(string, *string) (*model.User, error) {
	return nil, errDB4577
}

// username/available must not call a name free when it could not be checked
// (#4577).
func TestUsernameAvailable_DBFailureIs500(t *testing.T) {
	const body = `{"username":"alice"}`
	h, users, meta := newTestHandler(t)
	used := testutil.NewMockUsedUsernameRepository()

	h.SetUsernameLookups(findFailUserRepo{users}, used)
	assert.Equal(t, http.StatusInternalServerError, doPost(h.UsernameAvailable, body).Code, "user lookup")

	h.SetUsernameLookups(users, existsFailUsedUsernameRepo{used})
	assert.Equal(t, http.StatusInternalServerError, doPost(h.UsernameAvailable, body).Code, "used usernames")

	h.SetUsernameLookups(users, used)
	meta.FetchErr = errDB4577
	assert.Equal(t, http.StatusInternalServerError, doPost(h.UsernameAvailable, body).Code, "meta")

	meta.FetchErr = nil
	rec := doPost(h.UsernameAvailable, body)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"available":true}`, rec.Body.String())
}

// signup must not call an invitation code invalid when it could not be looked
// up (#4577).
func TestSignup_InvitationLookupDBFailureIs500(t *testing.T) {
	h, users, metaRepo := newTestHandler(t)
	metaRepo.Meta.DisableRegistration = true
	store := newMockTicketStore()
	store.tickets["code"] = &model.RegistrationTicket{ID: "t1", Code: "code"}
	store.findErr = errDB4577
	h.SetTicketStore(store)

	rec := doPost(h.Signup, `{"username":"alice","password":"pass","invitationCode":"code"}`)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.Empty(t, users.Users)

	store.findErr = nil
	rec = doPost(h.Signup, `{"username":"alice","password":"pass","invitationCode":"other"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVITATION_CODE_INVALID")
}
