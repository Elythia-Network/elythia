package i

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/core/twofactor"
)

func newEchoContext() *echo.Context {
	return echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), httptest.NewRecorder())
}

// twoFactorEndpoints lists every i/* handler that takes a two-factor code.
var twoFactorEndpoints = []struct {
	name string
	call func(h *Handler) func(*echo.Context) error
	body string
}{
	{"change-password", func(h *Handler) func(*echo.Context) error { return h.ChangePassword }, `{"currentPassword":"correct","newPassword":"newpass1","token":"%"}`},
	{"delete-account", func(h *Handler) func(*echo.Context) error { return h.DeleteAccount }, `{"password":"correct","token":"%"}`},
	{"regenerate-token", func(h *Handler) func(*echo.Context) error { return h.RegenerateToken }, `{"password":"correct","token":"%"}`},
	{"update-email", func(h *Handler) func(*echo.Context) error { return h.UpdateEmail }, `{"password":"correct","email":null,"token":"%"}`},
	{"2fa/register", func(h *Handler) func(*echo.Context) error { return h.TwoFARegister }, `{"password":"correct","token":"%"}`},
	{"2fa/unregister", func(h *Handler) func(*echo.Context) error { return h.TwoFAUnregister }, `{"password":"correct","token":"%"}`},
	{"2fa/register-key", func(h *Handler) func(*echo.Context) error { return h.TwoFARegisterKey }, `{"password":"correct","token":"%"}`},
	{"2fa/key-done", func(h *Handler) func(*echo.Context) error { return h.TwoFAKeyDone }, `{"password":"correct","token":"%","credential":{"id":"x"}}`},
	{"2fa/remove-key", func(h *Handler) func(*echo.Context) error { return h.TwoFARemoveKey }, `{"password":"correct","token":"%","credentialId":"c1"}`},
}

// 外れたコードは、パスワードの照合と同じ失敗の枠で 1 回と数える。空のコードと、
// 当たったコードは数えない。枠が尽きたら、正しいコードでも照合せずに 429 を返す。
func TestTwoFactorEndpoints_CountWrongCodes(t *testing.T) {
	for _, ep := range twoFactorEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			run := func(g *fakeGuard, code string) *httptest.ResponseRecorder {
				h, repo := newExtraHandler(t)
				h.roleProvider = &stubRoleProvider{policies: map[string]any{role.PolicyCanDeleteAccount: true, role.PolicyCanPurgeAccount: true}}
				svc, err := twofactor.NewWebAuthnService("https://example.com", "Misskey", nil)
				require.NoError(t, err)
				h.SetWebAuthn(svc, newInMemSKRepo())
				h.SetPasswordFailureGuard(g)
				user := setupUserWithPassword(repo, "u1", "correct")
				enableTwoFactorWithBackupCodes(repo, "u1")
				return postExtra(ep.call(h), strings.Replace(ep.body, "%", code, 1), user)
			}

			g := &fakeGuard{}
			rec := run(g, "000000")
			assert.Equal(t, http.StatusForbidden, rec.Code)
			assert.Contains(t, rec.Body.String(), "INVALID_TOKEN")
			assert.Equal(t, 1, g.failures(), "外れたコードを数えていない")

			g = &fakeGuard{}
			assert.Equal(t, http.StatusForbidden, run(g, "").Code)
			assert.Equal(t, 0, g.failures(), "空のコードを数えた")

			// 外れでも当たりでも同じ応答になること (照合していない)。
			for _, code := range []string{"backup1", "000000"} {
				assert.Equal(t, http.StatusTooManyRequests, run(&fakeGuard{limited: true}, code).Code, code)
			}
			g = &fakeGuard{}
			run(g, "backup1")
			assert.Equal(t, 0, g.failures(), "当たったコードを数えた")
		})
	}
}
