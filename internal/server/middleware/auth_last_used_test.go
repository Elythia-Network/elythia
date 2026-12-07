package middleware

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingLastUsed struct {
	mu  sync.Mutex
	ids []string
}

func (r *recordingLastUsed) Touch(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
}

// app access token で認証したリクエストだけを、token の id で記録する
// (#3065)。キャッシュに当たった 2 回目も、凍結された利用者も記録する (本家と同じ)。
func TestAuthenticate_RecordsAppTokenUse(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	tokenRepo := testutil.NewMockAccessTokenRepository()
	user := &model.User{ID: "u_lu", Username: "lu"}
	suspended := &model.User{ID: "u_lu_s", Username: "lus", IsSuspended: true}
	managed := "bot"
	pluginUser := &model.User{ID: "u_lu_p", Username: "lup", ManagedByPlugin: &managed}
	native := "nativetok0000016"
	userRepo.Tokens[native] = user
	for _, tok := range []struct {
		id, secret string
		user       *model.User
	}{{"at_lu", "app-secret", user}, {"at_lu_s", "susp-secret", suspended}, {"at_lu_p", "plugin-secret", pluginUser}} {
		h := sha256Hash(tok.secret)
		tokenRepo.Tokens[h] = &model.AccessToken{ID: tok.id, Hash: h, UserID: tok.user.ID, User: tok.user}
	}

	auth := NewAuthMiddleware(userRepo, tokenRepo)
	rec := &recordingLastUsed{}
	auth.SetLastUsedRecorder(rec)
	e := echo.New()
	send := func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		require.NoError(t, auth.Authenticate()(func(c *echo.Context) error {
			return c.NoContent(http.StatusOK)
		})(e.NewContext(req, w)))
		return w.Code
	}

	assert.Equal(t, http.StatusOK, send("app-secret"))
	assert.Equal(t, http.StatusOK, send("app-secret"), "second request hits the token cache")
	assert.Equal(t, http.StatusOK, send(native))
	assert.Equal(t, http.StatusOK, send("susp-secret"))
	assert.Equal(t, http.StatusUnauthorized, send("plugin-secret"), "a plugin-managed token is rejected from outside")
	assert.Equal(t, http.StatusUnauthorized, send("unknown"))
	assert.Equal(t, []string{"at_lu", "at_lu", "at_lu_s"}, rec.ids)
}

// 記録先を設定していなければ、何もしない (テストや部品だけの組み立て)。
func TestAuthenticate_NoLastUsedRecorder(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	tokenRepo := testutil.NewMockAccessTokenRepository()
	user := &model.User{ID: "u_lu_n", Username: "lun"}
	h := sha256Hash("n-secret")
	tokenRepo.Tokens[h] = &model.AccessToken{ID: "at_lu_n", Hash: h, UserID: user.ID, User: user}
	auth := NewAuthMiddleware(userRepo, tokenRepo)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer n-secret")
	w := httptest.NewRecorder()
	require.NoError(t, auth.Authenticate()(func(c *echo.Context) error {
		assert.NotNil(t, GetUser(c))
		return c.NoContent(http.StatusOK)
	})(echo.New().NewContext(req, w)))
	assert.Equal(t, http.StatusOK, w.Code)
}
