package role

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// primeAssignmentRepo counts the single and the batch reads, and runs onBatch
// between a batch read and its return.
type primeAssignmentRepo struct {
	*testutil.MockRoleAssignmentRepository
	single, batch int
	batchErr      error
	onBatch       func()
}

func (r *primeAssignmentRepo) ListByUser(userID string) ([]*model.RoleAssignment, error) {
	r.single++
	return r.MockRoleAssignmentRepository.ListByUser(userID)
}

func (r *primeAssignmentRepo) ListByUsers(userIDs []string) ([]*model.RoleAssignment, error) {
	r.batch++
	rows, err := r.MockRoleAssignmentRepository.ListByUsers(userIDs)
	if r.onBatch != nil {
		r.onBatch()
	}
	if r.batchErr != nil {
		return nil, r.batchErr
	}
	return rows, err
}

// primeUserRepo counts the reads that reach the database behind the user cache.
type primeUserRepo struct {
	*testutil.MockUserRepository
	single, batch int
}

func (r *primeUserRepo) FindByID(userID string) (*model.User, error) {
	r.single++
	return r.MockUserRepository.FindByID(userID)
}

func (r *primeUserRepo) FindManyByIDs(ids []string) ([]*model.User, error) {
	r.batch++
	return r.MockUserRepository.FindManyByIDs(ids)
}

// newPrimeService assigns role "manual" to every user u0..u(n-1), and role
// "extra" to u0.
func newPrimeService(t *testing.T, n int) (*Service, *testutil.MockRoleRepository, *primeAssignmentRepo, []string) {
	t.Helper()
	roles := testutil.NewMockRoleRepository()
	roles.Roles["manual"] = &model.Role{ID: "manual", Name: "manual", Target: model.RoleTargetManual}
	roles.Roles["extra"] = &model.Role{ID: "extra", Name: "extra", Target: model.RoleTargetManual}
	assigns := &primeAssignmentRepo{MockRoleAssignmentRepository: testutil.NewMockRoleAssignmentRepository(roles)}
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("u%d", i)
		require.NoError(t, assigns.Create(&model.RoleAssignment{ID: "a" + ids[i], UserID: ids[i], RoleID: "manual"}))
	}
	require.NoError(t, assigns.Create(&model.RoleAssignment{ID: "extra0", UserID: "u0", RoleID: "extra"}))
	return NewService(roles, assigns, testutil.NewMockMetaRepository(), gen), roles, assigns, ids
}

func roleIDsOf(t *testing.T, s *Service, userID string) []string {
	t.Helper()
	roles, err := s.GetUserRoles(userID)
	require.NoError(t, err)
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = r.ID
	}
	return out
}

func TestPrimeUserRoles_ReadsDoNotGrowWithUsers(t *testing.T) {
	for _, n := range []int{2, 9} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, _, assigns, ids := newPrimeService(t, n)
			// 割り当ての無い利用者も、無いことを覚える。重複と空のidは数えない。
			s.PrimeUserRoles(append([]string{"", "none", ids[0]}, ids...))
			assert.ElementsMatch(t, []string{"manual", "extra"}, roleIDsOf(t, s, "u0"))
			for _, uid := range ids[1:] {
				assert.Equal(t, []string{"manual"}, roleIDsOf(t, s, uid))
			}
			assert.Empty(t, roleIDsOf(t, s, "none"))
			assert.Equal(t, 1, assigns.batch)
			assert.Zero(t, assigns.single)

			s.PrimeUserRoles(ids)
			assert.Equal(t, 1, assigns.batch, "持っている利用者は引き直さない")
		})
	}
}

func TestPrimeUserRoles_NothingToBatch(t *testing.T) {
	s, _, assigns, ids := newPrimeService(t, 1)
	s.PrimeUserRoles(nil)
	s.PrimeUserRoles([]string{"", ids[0], ids[0]})
	assert.Zero(t, assigns.batch+assigns.single)
}

func TestPrimeUserRoles_FailureFallsBackToSingleReads(t *testing.T) {
	s, _, assigns, ids := newPrimeService(t, 3)
	assigns.batchErr = errors.New("db down")
	s.PrimeUserRoles(ids)
	assert.Equal(t, []string{"manual"}, roleIDsOf(t, s, "u1"), "失敗を「ロール無し」として覚えない")
	assert.Equal(t, 1, assigns.single)
	assert.Empty(t, s.userRoleFlights)
	assert.Empty(t, s.userRoleEpoch)
}

// 読んでいる間に割り当てが変わった利用者だけは、読んだ結果を覚えない。
func TestPrimeUserRoles_InvalidationDuringTheRead(t *testing.T) {
	s, _, assigns, ids := newPrimeService(t, 3)
	assigns.onBatch = func() {
		require.NoError(t, assigns.Delete("u1", "manual"))
		s.InvalidateUserRoleCache("u1")
	}
	s.PrimeUserRoles(ids)
	assert.Empty(t, roleIDsOf(t, s, "u1"))
	assert.Equal(t, 1, assigns.single)
	assert.Equal(t, []string{"manual"}, roleIDsOf(t, s, "u2"))
	assert.Equal(t, 1, assigns.single)
	assert.Empty(t, s.userRoleFlights)
	assert.Empty(t, s.userRoleEpoch)
}

func TestPrimeUserRoles_EntryEndsWithTheAssignment(t *testing.T) {
	s, _, assigns, ids := newPrimeService(t, 2)
	soon := time.Now().Add(time.Minute)
	assigns.Assignments["u1:manual"].ExpiresAt = &soon
	s.PrimeUserRoles(ids)
	assert.Equal(t, soon, s.userRoleCache["u1"].expiresAt)
	assert.True(t, s.userRoleCache["u0"].expiresAt.After(soon))
}

func TestPrimeUserRoles_ConditionalRolesReadUsersOnce(t *testing.T) {
	for _, n := range []int{2, 9} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, roles, assigns, ids := newPrimeService(t, n)
			roles.Roles["cond"] = &model.Role{ID: "cond", Target: model.RoleTargetConditional, CondFormula: datatypes.JSON(`{"type":"isBot"}`)}
			users := &primeUserRepo{MockUserRepository: testutil.NewMockUserRepository()}
			for _, uid := range ids {
				users.Users[uid] = &model.User{ID: uid, Username: uid, IsBot: uid == "u1"}
			}
			s.SetUserRepo(repository.NewCachedUserRepository(users))
			s.PrimeUserRoles(ids)
			assert.Equal(t, []string{"manual", "cond"}, roleIDsOf(t, s, "u1"))
			assert.NotContains(t, roleIDsOf(t, s, "u0"), "cond")
			assert.Equal(t, 1, users.batch)
			assert.Zero(t, users.single)
			assert.Equal(t, 1, assigns.batch)
			assert.Zero(t, assigns.single)
		})
	}
}

func TestUserRolesLookupAdapter_PrimeUserRoles(t *testing.T) {
	s, _, assigns, ids := newPrimeService(t, 2)
	NewUserRolesLookup(s).PrimeUserRoles(ids)
	assert.Equal(t, 1, assigns.batch)

	var unwired *UserRolesLookupAdapter
	assert.NotPanics(t, func() {
		unwired.PrimeUserRoles(ids)
		NewUserRolesLookup(nil).PrimeUserRoles(ids)
	})
}
