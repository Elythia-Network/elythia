package muting_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/core/muting"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// rendezvous returns a function that blocks until n goroutines called it.
func rendezvous(n int) func() {
	var wg sync.WaitGroup
	wg.Add(n)
	return func() {
		wg.Done()
		wg.Wait()
	}
}

// racingMutingRepo makes every caller finish its lookup before any of them
// writes, which is the interleaving two simultaneous requests can hit.
type racingMutingRepo struct {
	repository.MutingRepository
	afterLookup func()
}

func (r *racingMutingRepo) FindByPair(muterID, muteeID string) (*model.Muting, error) {
	m, err := r.MutingRepository.FindByPair(muterID, muteeID)
	r.afterLookup()
	return m, err
}

type racingRenoteMutingRepo struct {
	repository.RenoteMutingRepository
	afterLookup func()
}

func (r *racingRenoteMutingRepo) Exists(muterID, muteeID string) (bool, error) {
	ok, err := r.RenoteMutingRepository.Exists(muterID, muteeID)
	r.afterLookup()
	return ok, err
}

func openMutingDB(t *testing.T) (*gorm.DB, id.Generator) {
	t.Helper()
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	return db, idGen
}

func insertUser(t *testing.T, db *gorm.DB, idGen id.Generator) string {
	t.Helper()
	uid := idGen.Generate(time.Now())
	name := "mu" + strings.ToLower(uid)
	require.NoError(t, db.Exec(
		`INSERT INTO "user" (id, "updatedAt", username, "usernameLower") VALUES (?, NOW(), ?, ?)`, uid, name, name).Error)
	t.Cleanup(func() {
		db.Exec(`DELETE FROM "muting" WHERE "muterId" = ? OR "muteeId" = ?`, uid, uid)
		db.Exec(`DELETE FROM "renote_muting" WHERE "muterId" = ? OR "muteeId" = ?`, uid, uid)
		db.Exec(`DELETE FROM "user" WHERE id = ?`, uid)
	})
	return uid
}

// runTwice calls f from two goroutines and returns both errors.
func runTwice(f func() error) []error {
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = f() })
	}
	wg.Wait()
	return errs
}

// assertOneWinner checks that exactly one call succeeded and the other one
// was told that the mute already exists.
func assertOneWinner(t *testing.T, errs []error) {
	t.Helper()
	if errs[0] != nil {
		errs[0], errs[1] = errs[1], errs[0]
	}
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], muting.ErrAlreadyMuting)
}

func TestMute_SimultaneousCallsReportAlreadyMuting(t *testing.T) {
	expired := time.Now().Add(-time.Minute)
	cases := []struct {
		name string
		// leftover は掃除前の期限切れの行があるか。
		leftover bool
	}{
		{name: "no row", leftover: false},
		{name: "expired row left", leftover: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, idGen := openMutingDB(t)
			muter, mutee := insertUser(t, db, idGen), insertUser(t, db, idGen)
			repo := repository.NewMutingRepository(db)
			if tc.leftover {
				require.NoError(t, repo.Create(&model.Muting{ID: idGen.Generate(time.Now()), MuterID: muter, MuteeID: mutee, ExpiresAt: &expired}))
			}
			svc := muting.NewService(repository.NewUserRepository(db),
				&racingMutingRepo{MutingRepository: repo, afterLookup: rendezvous(2)}, idGen)

			assertOneWinner(t, runTwice(func() error {
				_, err := svc.Mute(muter, mutee, nil)
				return err
			}))
			muted, err := repo.Exists(muter, mutee)
			require.NoError(t, err)
			assert.True(t, muted)
		})
	}
}

func TestRenoteMute_SimultaneousCallsReportAlreadyMuting(t *testing.T) {
	db, idGen := openMutingDB(t)
	muter, mutee := insertUser(t, db, idGen), insertUser(t, db, idGen)
	svc := muting.NewRenoteService(repository.NewUserRepository(db),
		&racingRenoteMutingRepo{RenoteMutingRepository: repository.NewRenoteMutingRepository(db), afterLookup: rendezvous(2)}, idGen)

	assertOneWinner(t, runTwice(func() error {
		_, err := svc.Mute(muter, mutee)
		return err
	}))
}

func TestMute_ReplacesExpiredRow(t *testing.T) {
	db, idGen := openMutingDB(t)
	muter, mutee := insertUser(t, db, idGen), insertUser(t, db, idGen)
	repo := repository.NewMutingRepository(db)
	past := time.Now().Add(-time.Minute)
	require.NoError(t, repo.Create(&model.Muting{ID: idGen.Generate(time.Now()), MuterID: muter, MuteeID: mutee, ExpiresAt: &past}))
	svc := muting.NewService(repository.NewUserRepository(db), repo, idGen)

	// 期限が過去なら何もしない (期限切れの行にも触らない)。
	rec, err := svc.Mute(muter, mutee, &past)
	require.NoError(t, err)
	assert.Nil(t, rec)

	until := time.Now().Add(time.Hour)
	rec, err = svc.Mute(muter, mutee, &until)
	require.NoError(t, err)
	row, err := repo.FindByPair(muter, mutee)
	require.NoError(t, err)
	assert.Equal(t, rec.ID, row.ID)
	require.NotNil(t, row.ExpiresAt)
	assert.WithinDuration(t, until, *row.ExpiresAt, time.Second)

	// 期限内の行は、これまでどおり置き換えない。
	_, err = svc.Mute(muter, mutee, nil)
	assert.ErrorIs(t, err, muting.ErrAlreadyMuting)
}

// failingDeleteRepo fails to delete the expired row.
type failingDeleteRepo struct{ *testutil.MockMutingRepository }

func (failingDeleteRepo) Delete(*model.Muting) error { return errStub }

func TestMute_ExpiredRowFailures(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	newMock := func() *testutil.MockMutingRepository {
		m := testutil.NewMockMutingRepository()
		m.Mutings["old"] = &model.Muting{ID: "old", MuterID: "a", MuteeID: "b", ExpiresAt: &past}
		return m
	}
	cases := []struct {
		name string
		repo repository.MutingRepository
		// reloads は接続へ知らせる相手。行を消せたなら、作れなくても知らせる。
		reloads []string
	}{
		{name: "delete fails", repo: failingDeleteRepo{newMock()}, reloads: nil},
		{name: "create fails after the delete", repo: &failingMutingRepo{MockMutingRepository: newMock(), failCreate: true}, reloads: []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			users := testutil.NewMockUserRepository()
			addUser(users, "b")
			idGen, _ := id.NewGenerator("aidx")
			svc := muting.NewService(users, tc.repo, idGen)
			pub := &recordingReloadPublisher{}
			svc.SetRelationReloadPublisher(pub)
			_, err := svc.Mute("a", "b", nil)
			assert.ErrorIs(t, err, errStub)
			assert.Equal(t, tc.reloads, pub.users)
		})
	}
}
