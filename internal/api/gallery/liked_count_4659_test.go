package gallery_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/api/gallery"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// seedLikeTarget adds a new post of gal_u1 and returns its id and the request
// body naming it.
func seedLikeTarget(t *testing.T) (postID, body string) {
	t.Helper()
	postID = testIDGen.Generate(time.Now())
	seedPost(t, &model.GalleryPost{ID: postID, UpdatedAt: time.Now(), Title: "T", UserID: "gal_u1", FileIDs: []string{}, Tags: []string{}})
	return postID, `{"postId":"` + postID + `"}`
}

// assertLikes checks the stored likes of the post and its likedCount.
func assertLikes(t *testing.T, postID string, want int) {
	t.Helper()
	var rows int64
	require.NoError(t, testDB.Model(&model.GalleryLike{}).Where(`"postId" = ?`, postID).Count(&rows).Error)
	assert.EqualValues(t, want, rows, "gallery_like rows")
	var post model.GalleryPost
	require.NoError(t, testDB.First(&post, "id = ?", postID).Error)
	assert.Equal(t, want, post.LikedCount, "likedCount")
}

// hookRanking runs hook on the first ranking update.
type hookRanking struct {
	stubRanking
	hook func()
}

func (r *hookRanking) UpdateGalleryPostsRanking(ctx context.Context, postID string, score float64) error {
	if hook := r.hook; hook != nil {
		r.hook = nil
		hook()
	}
	return r.stubRanking.UpdateGalleryPostsRanking(ctx, postID, score)
}

// interleavingDB returns a connection of its own that runs hook once, right
// after the handler has checked that the user does not like the post yet.
func interleavingDB(t *testing.T, hook func()) *gorm.DB {
	t.Helper()
	db := testutil.MustOpenTestDB()
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	ran := false
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:interleave_4659", func(tx *gorm.DB) {
		if tx.Statement.Table == "gallery_like" && !ran {
			ran = true
			hook()
		}
	}))
	t.Cleanup(func() { assert.True(t, ran, "the hook must run") })
	return db
}

// When likedCount cannot be written, the like must not change either, and the
// ranking must not move.
func TestGallery_LikedCountFailureWritesNothing(t *testing.T) {
	cleanup()
	defer cleanup()
	me := &model.User{ID: "gal_u2"}
	postID, body := seedLikeTarget(t)
	rank := &stubRanking{}
	h := gallery.NewHandler(failingGalleryDB(t, "update", "gallery_post"), testIDGen, nil)
	h.SetRanking(rank)

	rec := doPost(h.PostsLike, body, me)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assertLikes(t, postID, 0)

	require.Equal(t, http.StatusNoContent, doPost(newHandler().PostsLike, body, me).Code)
	rec = doPost(h.PostsUnlike, body, me)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assertLikes(t, postID, 1)

	assert.Empty(t, rank.updates)
}

// An unlike handled while the like is still being answered must leave the row
// and likedCount in agreement.
func TestGallery_UnlikeDuringLikeKeepsLikedCount(t *testing.T) {
	cleanup()
	defer cleanup()
	me := &model.User{ID: "gal_u2"}
	postID, body := seedLikeTarget(t)
	rank := &hookRanking{hook: func() {
		assertLikes(t, postID, 1)
		assert.Equal(t, http.StatusNoContent, doPost(newHandler().PostsUnlike, body, me).Code)
	}}
	assert.Equal(t, http.StatusNoContent, doPost(newHandlerWithRanking(rank).PostsLike, body, me).Code)
	require.Len(t, rank.updates, 1, "the like must reach the ranking")
	assertLikes(t, postID, 0)
}

// Of two likes by the same user that both saw "not liked yet", the later one is
// told ALREADY_LIKED and counts nothing.
func TestGallery_ConcurrentLikeIsAlreadyLiked(t *testing.T) {
	cleanup()
	defer cleanup()
	me := &model.User{ID: "gal_u2"}
	postID, body := seedLikeTarget(t)
	h := gallery.NewHandler(interleavingDB(t, func() {
		assert.Equal(t, http.StatusNoContent, doPost(newHandler().PostsLike, body, me).Code)
	}), testIDGen, nil)
	rank := &stubRanking{}
	h.SetRanking(rank)
	rec := doPost(h.PostsLike, body, me)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "40e9ed56-a59c-473a-bf3f-f289c54fb5a7")
	assert.Empty(t, rank.updates)
	assertLikes(t, postID, 1)
}

// A post deleted after the handler found it is NO_SUCH_POST, not a server error.
func TestGallery_LikeOfJustDeletedPost(t *testing.T) {
	cleanup()
	defer cleanup()
	postID, body := seedLikeTarget(t)
	h := gallery.NewHandler(interleavingDB(t, func() {
		assert.NoError(t, testDB.Where("id = ?", postID).Delete(&model.GalleryPost{}).Error)
	}), testIDGen, nil)
	rec := doPost(h.PostsLike, body, &model.User{ID: "gal_u2"})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "56c06af3-1287-442f-9701-c93f7c4a62ff")
}

// Likes of a post older than the ranking window count, but do not move the
// ranking.
func TestGallery_LikeOfOldPostSkipsRanking(t *testing.T) {
	cleanup()
	defer cleanup()
	me := &model.User{ID: "gal_u2"}
	old := time.Now().Add(-4 * 24 * time.Hour)
	postID := testIDGen.Generate(old)
	seedPost(t, &model.GalleryPost{ID: postID, UpdatedAt: old, Title: "T", UserID: "gal_u1", FileIDs: []string{}, Tags: []string{}})
	rank := &stubRanking{}
	h := newHandlerWithRanking(rank)
	assert.Equal(t, http.StatusNoContent, doPost(h.PostsLike, `{"postId":"`+postID+`"}`, me).Code)
	assertLikes(t, postID, 1)
	assert.Equal(t, http.StatusNoContent, doPost(h.PostsUnlike, `{"postId":"`+postID+`"}`, me).Code)
	assertLikes(t, postID, 0)
	assert.Empty(t, rank.updates)
}
