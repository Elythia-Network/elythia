package federation_test

import (
	"testing"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestUserMentionResolver_WithUserLookup(t *testing.T) {
	userRepo := &failingUserRepoMR{MockUserRepository: testutil.NewMockUserRepository(), err: assert.AnError}
	r := federation.NewUserMentionResolver(userRepo, activitypub.NewURLBuilder("https://example.com"))
	r.SetLocalFederationObserver(localFederationAvailabilityStub{})
	users := map[string]*model.User{
		"on":  {ID: "on", Username: "alice", FederationStatus: model.FederationStatusOn},
		"off": {ID: "off", Username: "bob", FederationStatus: model.FederationStatusOff},
	}
	derived := r.WithUserLookup(func(userID string) (*model.User, error) {
		if u, ok := users[userID]; ok {
			return u, nil
		}
		return nil, gorm.ErrRecordNotFound
	})

	name, uri, err := derived.ResolveMention("on")
	require.NoError(t, err, "the lookup answers instead of the failing repository")
	assert.Equal(t, "@alice", name)
	assert.Equal(t, "https://example.com/users/on", uri)

	_, _, err = derived.ResolveMention("off")
	assert.ErrorIs(t, err, activitypub.ErrMentionUserNotFound, "the derived resolver keeps the local-only check")
	_, _, err = derived.ResolveMention("ghost")
	assert.ErrorIs(t, err, activitypub.ErrMentionUserNotFound)

	_, _, err = r.ResolveMention("on")
	assert.ErrorIs(t, err, assert.AnError, "the original resolver still reads the repository")
}

type countingMentionUsers struct {
	*testutil.MockUserRepository
	single, bulk int
	bulkErr      error
	lagging      string
}

func (r *countingMentionUsers) FindByID(id string) (*model.User, error) {
	r.single++
	return r.MockUserRepository.FindByID(id)
}

func (r *countingMentionUsers) FindManyByIDs(ids []string) ([]*model.User, error) {
	r.bulk++
	if r.bulkErr != nil {
		return nil, r.bulkErr
	}
	var out []*model.User
	for _, id := range ids {
		if u := r.Users[id]; u != nil && id != r.lagging {
			out = append(out, u)
		}
	}
	return out, nil
}

// WithUsers answers from one read, and looks up a user that the replica did not
// return (#4585).
func TestUserMentionResolver_WithUsers(t *testing.T) {
	repo := &countingMentionUsers{MockUserRepository: testutil.NewMockUserRepository(), lagging: "new"}
	for _, id := range []string{"a", "b", "new"} {
		repo.Users[id] = &model.User{ID: id, Username: id}
	}
	r := federation.NewUserMentionResolver(repo, activitypub.NewURLBuilder("https://example.com"))
	loaded, err := r.WithUsers([]string{"a", "b", "new", "gone"})
	require.NoError(t, err)
	for _, id := range []string{"a", "b"} {
		name, _, err := loaded.ResolveMention(id)
		require.NoError(t, err)
		assert.Equal(t, "@"+id, name)
	}
	assert.Equal(t, []int{0, 1}, []int{repo.single, repo.bulk})
	_, uri, err := loaded.ResolveMention("new")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/users/new", uri)
	_, _, err = loaded.ResolveMention("gone")
	require.ErrorIs(t, err, activitypub.ErrMentionUserNotFound)

	repo.bulkErr = assert.AnError
	_, err = r.WithUsers([]string{"a"})
	require.ErrorIs(t, err, assert.AnError)

	// 要求の中の引き方があれば、それを使い続ける。
	scoped := r.WithUserLookup(func(string) (*model.User, error) { return repo.Users["a"], nil })
	same, err := scoped.(activitypub.BulkMentionResolver).WithUsers([]string{"a"})
	require.NoError(t, err)
	assert.Same(t, scoped, same)
}
