package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func userkeyFixture(t *testing.T) (*Handler, *mockAuthSessionRepo, *testutil.MockUserRepository) {
	t.Helper()
	h, repo := newTestHandler()
	repo.apps["s1"] = &model.App{ID: "a1", Secret: "s1"}
	userID := "u1"
	user := &model.User{ID: "u1", Username: "alice"}
	repo.sessions["tok1"] = &model.AuthSession{ID: "sess1", Token: "tok1", AppID: "a1", UserID: &userID, User: user}
	appID := "a1"
	repo.accessTokens["a1:u1"] = &model.AccessToken{ID: "at1", Token: "mytoken", AppID: &appID, UserID: "u1"}
	userRepo := testutil.NewMockUserRepository()
	userRepo.Users["u1"] = user
	h.SetUserRepo(userRepo)
	return h, repo, userRepo
}

// auth/session/userkey answers 500 and keeps the session when the profile
// read fails, so the client can ask again instead of getting a user without
// the profile. A missing row still hands out the token (#4525).
func TestSessionUserkey_ProfileReadError(t *testing.T) {
	t.Run("read error", func(t *testing.T) {
		h, repo, userRepo := userkeyFixture(t)
		userRepo.FindProfileErr = errors.New("connection reset")

		rec := post(h.SessionUserkey, `{"appSecret":"s1","token":"tok1"}`, nil)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.NotContains(t, rec.Body.String(), "mytoken")
		assert.Contains(t, repo.sessions, "tok1", "セッションを消さないこと")
	})
	t.Run("missing row", func(t *testing.T) {
		h, repo, _ := userkeyFixture(t)

		rec := post(h.SessionUserkey, `{"appSecret":"s1","token":"tok1"}`, nil)
		require.Equal(t, http.StatusOK, rec.Code)
		var resp map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Equal(t, "mytoken", resp["accessToken"])
		user, ok := resp["user"].(map[string]any)
		require.True(t, ok, "user を返すこと")
		assert.Equal(t, "u1", user["id"])
		assert.Empty(t, repo.sessions)
	})
}

// miauth check answers ok:false without marking the token fetched when the
// profile read fails, so polling can fetch it later. A missing row still
// hands out the token with the user (#4525).
func TestMiAuthCheck_ProfileReadError(t *testing.T) {
	fixture := func() (*Handler, *mockAuthSessionRepo, *testutil.MockUserRepository, string) {
		h, repo := newTestHandler()
		sess := "sess-profile"
		repo.accessTokens["k"] = &model.AccessToken{ID: "at1", Token: "tok", UserID: "u1", Session: &sess}
		userRepo := testutil.NewMockUserRepository()
		userRepo.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
		return h, repo, userRepo, sess
	}
	t.Run("read error", func(t *testing.T) {
		h, repo, userRepo, sess := fixture()
		userRepo.FindProfileErr = errors.New("connection reset")

		rec := postMiAuthCheck(h, sess, userRepo)
		assert.JSONEq(t, `{"ok":false}`, rec.Body.String())
		assert.False(t, repo.accessTokens["k"].Fetched, "取得済みにしない")
	})
	t.Run("profile present", func(t *testing.T) {
		h, _, userRepo, sess := fixture()
		desc := "hello"
		userRepo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Description: &desc}

		rec := postMiAuthCheck(h, sess, userRepo)
		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		user, ok := out["user"].(map[string]any)
		require.True(t, ok, "user を返すこと")
		assert.Equal(t, desc, user["description"], "読んだプロフィールで包むこと")
	})
	t.Run("missing row", func(t *testing.T) {
		h, repo, userRepo, sess := fixture()

		rec := postMiAuthCheck(h, sess, userRepo)
		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		assert.Equal(t, true, out["ok"])
		assert.Contains(t, out, "user")
		assert.True(t, repo.accessTokens["k"].Fetched)
	})
}
