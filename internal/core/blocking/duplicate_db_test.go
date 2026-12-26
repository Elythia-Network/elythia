package blocking_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/blocking"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// racingBlockingRepo makes both callers finish Exists before either of them
// writes, which is the interleaving two simultaneous requests can hit.
type racingBlockingRepo struct {
	repository.BlockingRepository
	lookups *sync.WaitGroup
}

func (r *racingBlockingRepo) Exists(blockerID, blockeeID string) (bool, error) {
	ok, err := r.BlockingRepository.Exists(blockerID, blockeeID)
	r.lookups.Done()
	r.lookups.Wait()
	return ok, err
}

func TestBlock_SimultaneousCallsReportAlreadyBlocking(t *testing.T) {
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	users := make([]string, 2)
	for i := range users {
		uid := idGen.Generate(time.Now())
		name := "bl" + strings.ToLower(uid)
		require.NoError(t, db.Exec(
			`INSERT INTO "user" (id, "updatedAt", username, "usernameLower") VALUES (?, NOW(), ?, ?)`, uid, name, name).Error)
		t.Cleanup(func() {
			db.Exec(`DELETE FROM "blocking" WHERE "blockerId" = ? OR "blockeeId" = ?`, uid, uid)
			db.Exec(`DELETE FROM "user" WHERE id = ?`, uid)
		})
		users[i] = uid
	}

	var lookups sync.WaitGroup
	lookups.Add(2)
	svc := blocking.NewService(repository.NewUserRepository(db),
		&racingBlockingRepo{BlockingRepository: repository.NewBlockingRepository(db), lookups: &lookups},
		idGen, nil, nil, nil, nil)

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = svc.Block(users[0], users[1]) })
	}
	wg.Wait()
	if errs[0] != nil {
		errs[0], errs[1] = errs[1], errs[0]
	}
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], blocking.ErrAlreadyBlocking)
}
