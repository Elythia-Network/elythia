package flash

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A flash must not be returned without the author that could not be read
// (#4676). An author whose row is gone is only left out.
func TestFlash_AuthorReadFailureIs500(t *testing.T) {
	h, repo, likes := newHandler(t)
	repo.Flashes["f1"] = &model.Flash{ID: "f1", UserID: "u1", Title: "play", Visibility: "public", LikedCount: 1}
	require.NoError(t, likes.Create(&model.FlashLike{ID: "l1", UserID: "u1", FlashID: "f1"}))
	users := testutil.NewMockUserRepository()
	h.userRepo = users
	for _, tt := range []struct {
		name, body string
		handler    func(*echo.Context) error
	}{
		{"show", `{"flashId":"f1"}`, h.Show},
		{"my", `{}`, h.My},
		{"featured", `{}`, h.Featured},
		{"search", `{"query":"play"}`, h.Search},
		{"my-likes", `{}`, h.MyLikes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serve := func() (int, string) {
				c, rec := newReq(t, tt.body)
				setUser(c, "u1")
				require.NoError(t, tt.handler(c))
				return rec.Code, rec.Body.String()
			}
			users.FindManyByIDsErr = errors.New("db down")
			code, body := serve()
			assert.Equal(t, http.StatusInternalServerError, code, body)
			users.FindManyByIDsErr = nil
			code, body = serve()
			assert.Equal(t, http.StatusOK, code, body)
			assert.Contains(t, body, `"f1"`)
		})
	}
}
