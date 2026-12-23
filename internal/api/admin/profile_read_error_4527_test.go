package admin_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errProfileDB4527 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// admin/show-user must not answer a profile read failure with a profile-less
// user: the control panel would show an empty moderation note and overwrite
// the stored one when edited (#4527).
func TestShowUser_ProfileReadError(t *testing.T) {
	note := "keep me"
	cases := []struct {
		name     string
		profile  bool
		readErr  error
		wantCode int
		wantNote string
	}{
		{name: "read error is 500", profile: true, readErr: errProfileDB4527, wantCode: http.StatusInternalServerError},
		{name: "profile present", profile: true, wantCode: http.StatusOK, wantNote: note},
		{name: "missing row stays 200", wantCode: http.StatusOK, wantNote: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, userRepo, _, _ := newTestHandler(t)
			userRepo.Users["u1"] = &model.User{ID: "u1", Username: "alice", UsernameLower: "alice"}
			if tc.profile {
				userRepo.Profiles["u1"] = &model.UserProfile{UserID: "u1", ModerationNote: &note}
			}
			userRepo.FindProfileErr = tc.readErr

			rec := doPost(h.ShowUser, `{"userId":"u1","withSignins":false}`, adminUser)
			require.Equal(t, tc.wantCode, rec.Code, rec.Body.String())
			if tc.wantCode != http.StatusOK {
				assert.NotContains(t, rec.Body.String(), "moderationNote")
				return
			}
			var resp map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.Equal(t, tc.wantNote, resp["moderationNote"])
		})
	}
}

// admin/update-proxy-account must not write the description when the value
// before the update cannot be read, and must not answer with a profile-less
// MeDetailed (#4527).
func TestUpdateProxyAccount_ProfileReadError(t *testing.T) {
	old := "old"
	newProxy := func(t *testing.T, withProfile bool) (*apiadmin.Handler, *testutil.MockUserRepository, *model.User) {
		t.Helper()
		h, userRepo, _, _ := newTestHandler(t)
		proxy := &model.User{ID: "u-proxy", Username: "proxy.actor", UsernameLower: "proxy.actor"}
		require.NoError(t, userRepo.Create(proxy))
		if withProfile {
			require.NoError(t, userRepo.CreateProfile(&model.UserProfile{UserID: proxy.ID, Description: &old}))
		}
		h.SetSystemAccountFetcher(&stubSystemAccountFetcher{user: proxy})
		return h, userRepo, proxy
	}

	t.Run("read error before the update writes nothing", func(t *testing.T) {
		h, userRepo, proxy := newProxy(t, true)
		modlog := attachModLog(t, h)
		userRepo.FindProfileErr = errProfileDB4527

		rec := doPost(h.UpdateProxyAccount, `{"description":"new"}`, adminUser)
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())

		userRepo.FindProfileErr = nil
		prof, err := userRepo.FindProfileByUserID(proxy.ID)
		require.NoError(t, err)
		require.NotNil(t, prof.Description)
		assert.Equal(t, old, *prof.Description, "the description must not be written")
		assert.Empty(t, modlog.Snapshot(), "no moderation log without the value before (the handler returns before it would log)")
	})

	t.Run("read error for the response is 500", func(t *testing.T) {
		h, userRepo, _ := newProxy(t, true)
		userRepo.FindProfileErr = errProfileDB4527

		rec := doPost(h.UpdateProxyAccount, `{}`, adminUser)
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		assert.NotContains(t, rec.Body.String(), "proxy.actor")
	})

	t.Run("missing row keeps writing with a null before", func(t *testing.T) {
		h, _, _ := newProxy(t, false)
		modlog := attachModLog(t, h)

		rec := doPost(h.UpdateProxyAccount, `{"description":"new"}`, adminUser)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Eventually(t, func() bool { return len(modlog.Snapshot()) == 1 }, 500*time.Millisecond, 5*time.Millisecond)
		var info map[string]any
		require.NoError(t, json.Unmarshal(modlog.Snapshot()[0].Info, &info))
		assert.Nil(t, info["before"])
		assert.Equal(t, "new", info["after"])
	})
}
