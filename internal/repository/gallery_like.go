package repository

import (
	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// GalleryLikeRepository writes the `gallery_like` table together with the
// post's likedCount.
type GalleryLikeRepository interface {
	// Create inserts l and adds 1 to the post's likedCount in one transaction.
	// It returns ErrNotFound when the post is gone, and the unique violation as
	// is when the user already likes it, with nothing written.
	Create(l *model.GalleryLike) error
	// Delete removes userID's like of postID and subtracts 1 from the post's
	// likedCount in one transaction. It returns how many rows were deleted; when
	// that is 0 likedCount is left alone.
	Delete(userID, postID string) (int64, error)
}

type galleryLikeRepository struct {
	db *gorm.DB
}

// NewGalleryLikeRepository creates a new GalleryLikeRepository.
func NewGalleryLikeRepository(db *gorm.DB) GalleryLikeRepository {
	return &galleryLikeRepository{db: db}
}

func (r *galleryLikeRepository) Create(l *model.GalleryLike) error {
	return createLike(r.db, likedParent{table: "gallery_post", id: l.PostID}, l)
}

// 行を先に引かず、組で消す。先に引くと、遅れたレプリカでは直前のいいねが
// 見えず、取り消せない。
func (r *galleryLikeRepository) Delete(userID, postID string) (int64, error) {
	return deleteLike(r.db, likedParent{table: "gallery_post", id: postID}, &model.GalleryLike{},
		`"userId" = ? AND "postId" = ?`, userID, postID)
}
