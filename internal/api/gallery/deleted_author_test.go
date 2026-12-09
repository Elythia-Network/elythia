package gallery_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// seedDeletedAuthorPosts makes a post by a local user who deleted their
// account (#4385) and one by an active user.
func seedDeletedAuthorPosts(t *testing.T) {
	t.Helper()
	cleanup()
	require.NoError(t, testDB.Exec(`INSERT INTO "user" (id, username, "usernameLower", "avatarDecorations", "isDeleted") VALUES ('gal_gone', 'galgone', 'galgone', '[]', true) ON CONFLICT (id) DO UPDATE SET "isDeleted" = true`).Error)
	require.NoError(t, testDB.Exec(`INSERT INTO "user" (id, username, "usernameLower", "avatarDecorations", "isDeleted", host) VALUES ('gal_rgone', 'galrgone', 'galrgone', '[]', true, 'remote.example') ON CONFLICT (id) DO UPDATE SET "isDeleted" = true`).Error)
	t.Cleanup(func() {
		cleanup()
		testDB.Exec(`DELETE FROM "user" WHERE id IN ('gal_gone', 'gal_rgone')`)
	})
	seedPost(t, &model.GalleryPost{ID: "gp_del_a", UpdatedAt: time.Now(), Title: "AliveArt", UserID: "gal_u1", FileIDs: []string{}, Tags: []string{}, LikedCount: 1})
	seedPost(t, &model.GalleryPost{ID: "gp_del_g", UpdatedAt: time.Now(), Title: "GoneArt", UserID: "gal_gone", FileIDs: []string{}, Tags: []string{}, LikedCount: 2})
	seedPost(t, &model.GalleryPost{ID: "gp_del_0", UpdatedAt: time.Now(), Title: "RemoteArt", UserID: "gal_rgone", FileIDs: []string{}, Tags: []string{}, LikedCount: 1})
}

// The lists drop such a post for every viewer, moderators included. A deleted
// remote author's post is not affected.
func TestLists_DropDeletedLocalAuthor(t *testing.T) {
	seedDeletedAuthorPosts(t)
	mod := &model.User{ID: "gal_u2"}
	h := newHandlerWithRanking(&stubRanking{ids: []string{"gp_del_a", "gp_del_g", "gp_del_0"}})
	h.SetRoleChecker(&stubRoles{moderators: map[string]bool{"gal_u2": true}})
	for _, tc := range []struct {
		name string
		rec  func() string
	}{
		{"featured", func() string { return doPost(h.Featured, `{}`, mod).Body.String() }},
		{"popular", func() string { return doPost(h.Popular, `{}`, mod).Body.String() }},
		{"posts", func() string { return doPost(h.Posts, `{"limit":2}`, mod).Body.String() }},
	} {
		body := tc.rec()
		assert.Contains(t, body, "AliveArt", tc.name)
		assert.Contains(t, body, "RemoteArt", tc.name)
		assert.NotContains(t, body, "GoneArt", tc.name)
	}
}

// gallery/posts/show hides such a post from everyone but moderators.
func TestPostsShow_DeletedLocalAuthor(t *testing.T) {
	seedDeletedAuthorPosts(t)
	h := newHandler()
	h.SetRoleChecker(&stubRoles{moderators: map[string]bool{"gal_u2": true}})

	rec := doPost(h.PostsShow, `{"postId":"gp_del_g"}`, &model.User{ID: "gal_u1"})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "1137bf14-c5b0-4604-85bb-5b5371b1cd45")
	rec = doPost(h.PostsShow, `{"postId":"gp_del_g"}`, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = doPost(h.PostsShow, `{"postId":"gp_del_g"}`, &model.User{ID: "gal_u2"})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "GoneArt")
}

// Liking such a post answers as for a missing post and writes nothing.
func TestPostsLike_DeletedLocalAuthor(t *testing.T) {
	seedDeletedAuthorPosts(t)
	h := newHandler()
	rec := doPost(h.PostsLike, `{"postId":"gp_del_g"}`, &model.User{ID: "gal_u1"})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "56c06af3-1287-442f-9701-c93f7c4a62ff")
	var n int64
	require.NoError(t, testDB.Model(&model.GalleryLike{}).Where(`"postId" = ?`, "gp_del_g").Count(&n).Error)
	assert.Zero(t, n)
}
