package clips

import (
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingOwners fails every read of a user.
type failingOwners struct{ *testutil.MockUserRepository }

func (failingOwners) FindByID(string) (*model.User, error)          { return nil, errDB4577 }
func (failingOwners) FindManyByIDs([]string) ([]*model.User, error) { return nil, errDB4577 }

// A clip must not be returned without the owner that could not be read (#4676),
// except right after it was saved.
func TestClips_OwnerReadFailure(t *testing.T) {
	h, repo, favs := newStubHandler(t)
	repo.Clips["c1"] = &model.Clip{ID: "c1", UserID: "u1", Name: "one", IsPublic: true}
	repo.Clips["c2"] = &model.Clip{ID: "c2", UserID: "u2", Name: "two", IsPublic: true}
	require.NoError(t, favs.Create(&model.ClipFavorite{ID: "f1", UserID: "u1", ClipID: "c1"}))
	require.NoError(t, favs.Create(&model.ClipFavorite{ID: "f2", UserID: "u1", ClipID: "c2"}))

	h.userRepo = failingOwners{testutil.NewMockUserRepository()}
	assert.Equal(t, http.StatusInternalServerError, postStubWithBody(t, h.Show, `{"clipId":"c1"}`, "u1").Code)
	assert.Equal(t, http.StatusInternalServerError, postStubWithBody(t, h.List, `{}`, "u1").Code)
	assert.Equal(t, http.StatusInternalServerError, postStubWithBody(t, h.MyFavorites, `{}`, "u1").Code)
	_, ok := h.ShowForVisitor("c1")
	assert.False(t, ok)
	_, err := h.PackForEmbed(repo.Clips["c1"])
	require.ErrorIs(t, err, errDB4577)

	rec := postStubWithBody(t, h.Update, `{"clipId":"c1","name":"renamed"}`, "u1")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "renamed")
	rec = postStubWithBody(t, h.Create, `{"name":"new"}`, "u1")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"new"`)

	// 持ち主の行が無いだけなら、今までどおり user を省いて返す。
	h.userRepo = testutil.NewMockUserRepository()
	for _, handler := range []struct {
		name string
		code int
	}{{"show", postStubWithBody(t, h.Show, `{"clipId":"c1"}`, "u1").Code}, {"my-favorites", postStubWithBody(t, h.MyFavorites, `{}`, "u1").Code}} {
		assert.Equal(t, http.StatusOK, handler.code, handler.name)
	}
	_, ok = h.ShowForVisitor("c1")
	assert.True(t, ok)
}
