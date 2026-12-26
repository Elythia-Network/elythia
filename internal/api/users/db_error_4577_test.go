package users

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

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

type existsFailListFavoriteRepo struct {
	*testutil.MockUserListFavoriteRepository
}

func (existsFailListFavoriteRepo) Exists(string, string) (bool, error) { return false, errDB4577 }

type deleteFailMemoRepo struct {
	*testutil.MockUserMemoRepository
}

func (deleteFailMemoRepo) Delete(string, string) error { return errDB4577 }

// A database failure must not read as "no such user" (#4577).
func TestUsers_UserLookupDBFailureIs500(t *testing.T) {
	me := &model.User{ID: "me"}
	for _, tt := range []struct {
		name, notFoundID string
		handler          func(*Handler) func(*echo.Context) error
	}{
		{"followers", "27fa5435-88ab-43de-9360-387de88727cd", func(h *Handler) func(*echo.Context) error { return h.Followers }},
		{"following", "63e4aba4-4156-4e53-be25-c9559e42d71b", func(h *Handler) func(*echo.Context) error { return h.Following }},
		{"update-memo", "6fef56f3-e765-4957-88e5-c6f65329b8a5", func(h *Handler) func(*echo.Context) error { return h.UpdateMemo }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			rec := postStub(tt.handler(h), `{"userId":"ghost"}`, me)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), tt.notFoundID)

			repo.FindErr = errDB4577
			rec = postStub(tt.handler(h), `{"userId":"ghost"}`, me)
			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		})
	}
}

// Clearing a memo that could not be deleted must not answer 204 (#4577).
func TestUpdateMemo_DeleteDBFailureIs500(t *testing.T) {
	h, repo := newTestHandler(t)
	repo.Users["u2"] = &model.User{ID: "u2", Username: "bob"}
	h.SetMemoRepo(deleteFailMemoRepo{testutil.NewMockUserMemoRepository()})
	rec := postStub(h.UpdateMemo, `{"userId":"u2","memo":null}`, &model.User{ID: "me"})
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}

// users/lists/favorite and unfavorite must not guess when the current state
// cannot be read (#4577).
func TestListsFavorite_ExistsDBFailureIs500(t *testing.T) {
	h, _ := newTestHandler(t)
	favs := testutil.NewMockUserListFavoriteRepository()
	h.SetUserListFavoriteRepo(existsFailListFavoriteRepo{favs})
	me := &model.User{ID: "me"}
	assert.Equal(t, http.StatusInternalServerError, postStub(h.ListsFavorite, `{"listId":"l1"}`, me).Code)
	assert.Empty(t, favs.Favorites)
	assert.Equal(t, http.StatusInternalServerError, postStub(h.ListsUnfavorite, `{"listId":"l1"}`, me).Code)
}
