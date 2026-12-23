package resetpassword

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/misc/id"
	miscsmtp "github.com/elythia-network/elythia/internal/misc/smtp"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4527 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// failingLookupUserRepo fails the user or profile lookup like a database
// outage, leaving the rest of mockUserRepo as is.
type failingLookupUserRepo struct {
	*mockUserRepo
	userErr, profileErr error
}

func (m *failingLookupUserRepo) FindByUsernameLower(username string, host *string) (*model.User, error) {
	if m.userErr != nil {
		return nil, m.userErr
	}
	return m.mockUserRepo.FindByUsernameLower(username, host)
}

func (m *failingLookupUserRepo) FindProfileByUserID(userID string) (*model.UserProfile, error) {
	if m.profileErr != nil {
		return nil, m.profileErr
	}
	return m.mockUserRepo.FindProfileByUserID(userID)
}

// failingCreateResetRepo fails saving the reset request like a database outage.
type failingCreateResetRepo struct {
	*mockResetRepo
}

func (r *failingCreateResetRepo) Create(*model.PasswordResetRequest) error { return errDB4527 }

// request-reset-password must not answer a database failure with the 204 of
// an unknown user: the mail is not sent and nobody can tell why (#4527).
// Unknown users and missing profile rows keep the 204.
func TestRequestReset_DBFailureIs500(t *testing.T) {
	email := "test@example.com"
	cases := []struct {
		name       string
		profile    bool
		userErr    error
		profileErr error
		createErr  bool
		wantCode   int
	}{
		{name: "user lookup failure", profile: true, userErr: errDB4527, wantCode: http.StatusInternalServerError},
		{name: "profile lookup failure", profile: true, profileErr: errDB4527, wantCode: http.StatusInternalServerError},
		{name: "saving the request fails", profile: true, createErr: true, wantCode: http.StatusInternalServerError},
		{name: "missing profile row stays 204", wantCode: http.StatusNoContent},
		{name: "success", profile: true, wantCode: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := newMockUserRepo()
			base.users["u1"] = &model.User{ID: "u1", Username: "testuser", UsernameLower: "testuser"}
			if tc.profile {
				base.profiles["u1"] = &model.UserProfile{UserID: "u1", Email: &email, EmailVerified: true}
			}
			userRepo := &failingLookupUserRepo{mockUserRepo: base, userErr: tc.userErr, profileErr: tc.profileErr}
			resetRepo := newMockResetRepo()
			idGen, _ := id.NewGenerator("aidx")
			var h *Handler
			if tc.createErr {
				h = NewHandler(userRepo, &failingCreateResetRepo{mockResetRepo: resetRepo}, idGen, nil, nil)
			} else {
				h = NewHandler(userRepo, resetRepo, idGen, nil, nil)
			}
			sent := make(chan string, 1)
			h.SetEmailSender(func(to string, _ miscsmtp.Message) { sent <- to })

			rec := post(h.RequestReset, `{"username":"testuser","email":"test@example.com"}`)
			require.Equal(t, tc.wantCode, rec.Code, rec.Body.String())
			if tc.name == "success" {
				assert.Len(t, resetRepo.requests, 1)
				assert.Equal(t, email, <-sent)
				return
			}
			assert.Empty(t, resetRepo.requests)
			assert.Empty(t, sent, "no mail without a saved request")
		})
	}
}
