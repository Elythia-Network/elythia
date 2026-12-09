package users

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// users/gallery/posts and users/pages return nothing for a local user who
// deleted their account, except to moderators (#4385).
func TestContentLists_DeletedLocalUser(t *testing.T) {
	gone := &model.User{ID: "gone", Username: "gone", UsernameLower: "gone", IsDeleted: true}
	for _, tt := range []struct {
		name   string
		viewer *model.User
		want   int
	}{
		{"anonymous", nil, 0},
		{"user", &model.User{ID: "alice"}, 0},
		{"moderator", &model.User{ID: "mod"}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, userRepo := newTestHandler(t)
			h.SetModeratorChecker(visibilityModStub{modID: "mod"})
			userRepo.Users["gone"] = gone
			h.SetGalleryRepo(&stubGalleryRepo{posts: []*model.GalleryPost{
				{ID: "g1", UserID: "gone", Title: "t1", User: gone},
			}})
			pages := testutil.NewMockPageRepository()
			require.NoError(t, pages.Create(&model.Page{ID: "p1", UserID: "gone", Visibility: model.PageVisibilityPublic}))
			h.SetPageRepo(pages)

			for name, fn := range map[string]func() *http.Response{
				"gallery": func() *http.Response { return postStub(h.GalleryPosts, `{"userId":"gone"}`, tt.viewer).Result() },
				"pages":   func() *http.Response { return postStub(h.Pages, `{"userId":"gone"}`, tt.viewer).Result() },
			} {
				res := fn()
				require.Equal(t, http.StatusOK, res.StatusCode, name)
				var rows []map[string]any
				require.NoError(t, json.NewDecoder(res.Body).Decode(&rows), name)
				assert.Len(t, rows, tt.want, name)
			}
		})
	}
}
