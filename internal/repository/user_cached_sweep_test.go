package repository_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// newWarmUserCache returns a cache with a one-hour TTL holding n users (by id,
// by URI and with a profile) and n invalidation marks of each kind.
func newWarmUserCache(t *testing.T, n int) *repository.CachedUserRepository {
	t.Helper()
	inner := newCountingUserRepo()
	add := func(id string) string {
		uri := "https://remote.example/users/" + id
		inner.users[id] = &model.User{ID: id, URI: &uri}
		return uri
	}
	cached := repository.NewCachedUserRepositoryWithTTL(inner, time.Hour)
	for i := range n {
		uri := add(fmt.Sprintf("u%d", i))
		cached.Invalidate(fmt.Sprintf("gone%d", i))
		cached.InvalidateURI(fmt.Sprintf("https://remote.example/gone/%d", i))
		_, err := cached.FindByURI(uri)
		require.NoError(t, err)
		_, err = cached.FindProfileByUserID(fmt.Sprintf("u%d", i))
		require.True(t, repository.IsNotFound(err))
	}
	add("fresh")
	return cached
}

// Whichever map is stored into, the expired entries of all of them are
// dropped once per TTL, without waiting for the entry limit.
func TestCachedUserRepository_SweepsExpiredEntriesBelowTheLimit(t *testing.T) {
	const n = 8
	stores := map[string]struct {
		store                 func(c *repository.CachedUserRepository) error
		users, profiles, uris int
	}{
		"user": {func(c *repository.CachedUserRepository) error {
			_, err := c.FindByID("fresh")
			return err
		}, 1, 0, 0},
		"profile": {func(c *repository.CachedUserRepository) error {
			_, err := c.FindProfileByUserID("fresh")
			if repository.IsNotFound(err) {
				return nil
			}
			return err
		}, 0, 1, 0},
		"uri": {func(c *repository.CachedUserRepository) error {
			_, err := c.FindByURI("https://remote.example/users/missing")
			if repository.IsNotFound(err) {
				return nil
			}
			return err
		}, 0, 0, 1},
	}
	for name, tt := range stores {
		t.Run(name, func(t *testing.T) {
			cached := newWarmUserCache(t, n)
			repository.AgeUserCache(cached, 2*time.Hour)

			require.NoError(t, tt.store(cached))

			users, profiles, uris, uriIndex := repository.UserCacheSizes(cached)
			assert.Equal(t, tt.users, users)
			assert.Equal(t, tt.profiles, profiles)
			assert.Equal(t, tt.uris, uris)
			assert.Zero(t, uriIndex)
			ids, uriMarks := repository.UserCacheMarks(cached)
			assert.Zero(t, ids)
			assert.Zero(t, uriMarks)
		})
	}
}

// The maps are not scanned again within the TTL, and a sweep keeps the entries
// and the marks that are still in use.
func TestCachedUserRepository_SweepKeepsLiveEntries(t *testing.T) {
	const n = 8
	cached := newWarmUserCache(t, n)

	repository.AgeUserCache(cached, 40*time.Minute)
	swept := repository.UserCacheSweptAt(cached)
	_, err := cached.FindByURI("https://remote.example/users/fresh")
	require.NoError(t, err)
	cached.Invalidate("recent")
	cached.InvalidateURI("https://remote.example/recent")
	users, profiles, uris, _ := repository.UserCacheSizes(cached)
	assert.Equal(t, []int{n + 1, n, n + 1}, []int{users, profiles, uris}, "nothing expired yet")
	assert.Equal(t, swept, repository.UserCacheSweptAt(cached), "swept once per TTL")

	repository.AgeUserCache(cached, 40*time.Minute)
	_, err = cached.FindProfileByUserID("fresh")
	require.True(t, repository.IsNotFound(err))
	users, profiles, uris, uriIndex := repository.UserCacheSizes(cached)
	assert.Equal(t, []int{1, 1, 1, 1}, []int{users, profiles, uris, uriIndex})
	ids, uriMarks := repository.UserCacheMarks(cached)
	assert.Equal(t, []int{1, 1}, []int{ids, uriMarks})
	assert.WithinDuration(t, time.Now(), repository.UserCacheSweptAt(cached), time.Minute)
}

// With a TTL shorter than the replica lag allowance, a mark younger than the
// allowance survives the sweep: a bulk read must still not store the row.
func TestCachedUserRepository_SweepKeepsMarksForBulkReads(t *testing.T) {
	inner := newCountingUserRepo()
	inner.users["u1"] = &model.User{ID: "u1"}
	cached := repository.NewCachedUserRepositoryWithTTL(inner, time.Second)
	cached.Invalidate("u1")
	repository.AgeUserCache(cached, 10*time.Second)

	_, err := cached.FindManyByIDs([]string{"u1"})
	require.NoError(t, err)
	users, _, _, _ := repository.UserCacheSizes(cached)
	assert.Zero(t, users, "a lagging replica may have returned the old row")
}
