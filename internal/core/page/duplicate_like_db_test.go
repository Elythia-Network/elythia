package page_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/page"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// racingLikeRepo makes both callers finish the "already liked" check before
// either of them writes.
type racingLikeRepo struct {
	repository.PageLikeRepository
	checked *sync.WaitGroup
}

func (r *racingLikeRepo) Exists(userID, pageID string) (bool, error) {
	ok, err := r.PageLikeRepository.Exists(userID, pageID)
	r.checked.Done()
	r.checked.Wait()
	return ok, err
}

func TestLike_SimultaneousCallsReportAlreadyLiked(t *testing.T) {
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	newUser := func() string {
		uid := idGen.Generate(time.Now())
		name := "lk" + strings.ToLower(uid)
		require.NoError(t, db.Exec(
			`INSERT INTO "user" (id, "updatedAt", username, "usernameLower") VALUES (?, NOW(), ?, ?)`, uid, name, name).Error)
		t.Cleanup(func() { db.Exec(`DELETE FROM "user" WHERE id = ?`, uid) })
		return uid
	}
	owner, liker := newUser(), newUser()
	uid := idGen.Generate(time.Now())
	repo := repository.NewPageRepository(db)
	require.NoError(t, repo.Create(&model.Page{
		ID: uid, UpdatedAt: time.Now(), UserID: owner, Visibility: model.PageVisibilityPublic, Title: "t", Name: "n" + uid, Content: []byte("[]"), Variables: []byte("[]"), Font: "sans-serif",
	}))

	checked := &sync.WaitGroup{}
	checked.Add(2)
	svc := page.NewService(repo, &racingLikeRepo{repository.NewPageLikeRepository(db), checked}, idGen)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = svc.Like(liker, uid) })
	}
	wg.Wait()
	if errs[0] != nil {
		errs[0], errs[1] = errs[1], errs[0]
	}
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], page.ErrAlreadyLiked)
	got, err := repo.FindByID(uid)
	require.NoError(t, err)
	assert.Equal(t, 1, got.LikedCount)
}
