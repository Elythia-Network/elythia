package flash_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/flash"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// racingLikeRepo makes both callers finish the "already liked" check before
// either of them writes.
type racingLikeRepo struct {
	repository.FlashLikeRepository
	checked *sync.WaitGroup
}

func (r *racingLikeRepo) Exists(userID, flashID string) (bool, error) {
	ok, err := r.FlashLikeRepository.Exists(userID, flashID)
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
	repo := repository.NewFlashRepository(db)
	require.NoError(t, repo.Create(&model.Flash{
		ID: uid, UpdatedAt: time.Now(), UserID: owner, Visibility: "public", Title: "t", Permissions: []string{},
	}))

	checked := &sync.WaitGroup{}
	checked.Add(2)
	svc := flash.NewService(repo, &racingLikeRepo{repository.NewFlashLikeRepository(db), checked}, idGen)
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
	assert.ErrorIs(t, errs[1], flash.ErrAlreadyLiked)
	got, err := repo.FindByID(uid)
	require.NoError(t, err)
	assert.Equal(t, 1, got.LikedCount)
}
