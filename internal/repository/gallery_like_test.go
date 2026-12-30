package repository

import (
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// insertGalleryPostForLike adds a gallery post of userID and removes it, with
// its likes, after the test.
func insertGalleryPostForLike(t *testing.T, id, userID string) {
	t.Helper()
	require.NoError(t, testDB.Create(&model.GalleryPost{ID: id, UpdatedAt: time.Now(), Title: "t", UserID: userID, FileIDs: []string{}, Tags: []string{}}).Error)
	t.Cleanup(func() {
		testDB.Exec(`DELETE FROM "gallery_like" WHERE "postId" = ?`, id)
		testDB.Exec(`DELETE FROM "gallery_post" WHERE id = ?`, id)
	})
}

func galleryLikeState(t *testing.T, postID string) (rows int64, count int) {
	t.Helper()
	require.NoError(t, testDB.Model(&model.GalleryLike{}).Where(`"postId" = ?`, postID).Count(&rows).Error)
	var post model.GalleryPost
	require.NoError(t, testDB.First(&post, "id = ?", postID).Error)
	return rows, post.LikedCount
}

func TestGalleryLikeRepository_KeepsLikedCount(t *testing.T) {
	repo := NewGalleryLikeRepository(testDB)
	author := insertTestUser(t, "u_glc_1", "glcuser1")
	defer cleanupUser(t, author.ID)
	liker := insertTestUser(t, "u_glc_2", "glcuser2")
	defer cleanupUser(t, liker.ID)
	insertGalleryPostForLike(t, "gl_cnt_1", author.ID)
	insertGalleryPostForLike(t, "gl_cnt_2", author.ID)
	like := func(id, userID, postID string) *model.GalleryLike {
		return &model.GalleryLike{ID: id, UserID: userID, PostID: postID}
	}
	assertState := func(postID string, wantRows int64, wantCount int) {
		t.Helper()
		rows, count := galleryLikeState(t, postID)
		assert.Equal(t, wantRows, rows)
		assert.Equal(t, wantCount, count)
	}
	setCount := func(n int) {
		require.NoError(t, testDB.Model(&model.GalleryPost{}).Where("id = ?", "gl_cnt_1").UpdateColumn("likedCount", n).Error)
	}

	require.NoError(t, repo.Create(like("glc_l1", liker.ID, "gl_cnt_1")))
	require.NoError(t, repo.Create(like("glc_l2", author.ID, "gl_cnt_1")))
	require.NoError(t, repo.Create(like("glc_l3", liker.ID, "gl_cnt_2")))
	assertState("gl_cnt_1", 2, 2)

	// 既にいいね済みなら、数も増やさない。
	assert.True(t, IsUniqueViolation(repo.Create(like("glc_l4", liker.ID, "gl_cnt_1"))))
	assertState("gl_cnt_1", 2, 2)

	// 消すのは、その人のその投稿へのいいねだけ。
	n, err := repo.Delete(liker.ID, "gl_cnt_1")
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assertState("gl_cnt_1", 1, 1)
	assertState("gl_cnt_2", 1, 1)

	// 行が無ければ数を減らさない。
	n, err = repo.Delete(liker.ID, "gl_cnt_1")
	require.NoError(t, err)
	assert.Zero(t, n)
	assertState("gl_cnt_1", 1, 1)

	// 数がずれて0になっていた行でも、負にはしない。
	setCount(0)
	n, err = repo.Delete(author.ID, "gl_cnt_1")
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assertState("gl_cnt_1", 0, 0)

	// 数を書けなければ (integerの上限)、いいねの行も残さない。
	setCount(math.MaxInt32)
	require.Error(t, repo.Create(like("glc_l5", liker.ID, "gl_cnt_1")))
	assertState("gl_cnt_1", 0, math.MaxInt32)

	assert.ErrorIs(t, repo.Create(like("glc_l6", liker.ID, "gone")), ErrNotFound)
}

// いいねと取り消しが重なっても、数は残った行の数と一致する。
func TestGalleryLikeRepository_ConcurrentLikeAndUnlike(t *testing.T) {
	repo := NewGalleryLikeRepository(testDB)
	user := insertTestUser(t, "u_glc_3", "glcuser3")
	defer cleanupUser(t, user.ID)
	insertGalleryPostForLike(t, "gl_cnt_3", user.ID)

	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := range 25 {
				if err := repo.Create(&model.GalleryLike{ID: fmt.Sprintf("glr_%d_%d", w, i), UserID: user.ID, PostID: "gl_cnt_3"}); err != nil {
					assert.True(t, IsUniqueViolation(err), "%v", err)
				}
				_, err := repo.Delete(user.ID, "gl_cnt_3")
				assert.NoError(t, err)
			}
		})
	}
	wg.Wait()
	rows, count := galleryLikeState(t, "gl_cnt_3")
	assert.EqualValues(t, rows, count)
}
