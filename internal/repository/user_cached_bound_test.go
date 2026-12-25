package repository_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// A key wider than its column matches no row: it is answered as not found
// without a query and without a cache entry, however often it is asked for.
func TestCachedUserRepository_KeyWiderThanTheColumnIsNotCached(t *testing.T) {
	inner := newCountingUserRepo()
	cached := repository.NewCachedUserRepositoryWithTTL(inner, time.Hour)

	for i := range 3 {
		// 幅より 1 文字だけ長い。
		longID := strings.Repeat("a", 32) + fmt.Sprint(i)
		require.Len(t, longID, 33)
		_, err := cached.FindByID(longID)
		require.ErrorIs(t, err, repository.ErrNotFound)
		_, err = cached.FindProfileByUserID(longID)
		require.ErrorIs(t, err, repository.ErrNotFound)
		longURI := "https://remote.example/" + strings.Repeat("u", 512-len("https://remote.example/")) + fmt.Sprint(i)
		require.Len(t, longURI, 513)
		_, err = cached.FindByURI(longURI)
		require.ErrorIs(t, err, repository.ErrNotFound)
	}
	assert.Zero(t, inner.findByIDCalls.Load())
	assert.Zero(t, inner.findProfileByUserIDCalls.Load())
	assert.Zero(t, inner.findByURICalls.Load())
	users, profiles, uris, _ := repository.UserCacheSizes(cached)
	assert.Zero(t, users)
	assert.Zero(t, profiles)
	assert.Zero(t, uris)

	// 幅ちょうどの値は引く (列は文字数で数えるので、非 ASCII も 32 文字まで)。
	for _, id := range []string{strings.Repeat("a", 32), strings.Repeat("あ", 32)} {
		_, err := cached.FindByID(id)
		require.True(t, repository.IsNotFound(err))
		_, err = cached.FindProfileByUserID(id)
		require.True(t, repository.IsNotFound(err))
	}
	_, err := cached.FindByURI("https://remote.example/" + strings.Repeat("u", 512-len("https://remote.example/")))
	require.True(t, repository.IsNotFound(err))
	assert.EqualValues(t, 2, inner.findByIDCalls.Load())
	assert.EqualValues(t, 2, inner.findProfileByUserIDCalls.Load())
	assert.EqualValues(t, 1, inner.findByURICalls.Load())
	users, profiles, uris, _ = repository.UserCacheSizes(cached)
	assert.Equal(t, 2, users)
	assert.Equal(t, 2, profiles)
	assert.Equal(t, 1, uris)
}

// The maps stay within maxEntries while nothing has expired: keys that are
// asked for once and never again cannot pile up past the limit.
func TestCachedUserRepository_StaysWithinMaxEntriesWithoutExpiry(t *testing.T) {
	const limit = 16
	inner := newCountingUserRepo()
	for i := range 4 {
		id := fmt.Sprintf("real%d", i)
		uri := "https://remote.example/users/" + id
		inner.users[id] = &model.User{ID: id, URI: &uri}
	}
	cached := repository.NewCachedUserRepositoryWithTTL(inner, time.Hour)
	cached.SetMaxEntriesForTest(limit)

	for i := range 10 * limit {
		// 実在する利用者 (URI の索引に載る) と、存在しないキーを混ぜる。
		real := fmt.Sprintf("real%d", i%4)
		_, err := cached.FindByURI("https://remote.example/users/" + real)
		require.NoError(t, err)
		_, err = cached.FindByID(fmt.Sprintf("missing%d", i))
		require.True(t, repository.IsNotFound(err))
		_, err = cached.FindProfileByUserID(fmt.Sprintf("missing%d", i))
		require.True(t, repository.IsNotFound(err))
		_, err = cached.FindByURI(fmt.Sprintf("https://remote.example/missing/%d", i))
		require.True(t, repository.IsNotFound(err))

		users, profiles, uris, uriIndex := repository.UserCacheSizes(cached)
		require.LessOrEqual(t, users, limit, "users after %d", i)
		require.LessOrEqual(t, profiles, limit, "profiles after %d", i)
		require.LessOrEqual(t, uris, limit, "byURI after %d", i)
		require.LessOrEqual(t, uriIndex, uris, "the URI index holds no URI the cache dropped")
	}
	users, profiles, uris, _ := repository.UserCacheSizes(cached)
	// 上限に届いたら 1/8 を空けるので、毎回の走査にはならない。空にもしない。
	assert.GreaterOrEqual(t, users, limit-1-limit/8)
	assert.GreaterOrEqual(t, profiles, limit-1-limit/8)
	assert.GreaterOrEqual(t, uris, limit-1-limit/8)

	// 捨てられた利用者は、次に引けば DB から戻る。
	u, err := cached.FindByID("real0")
	require.NoError(t, err)
	assert.Equal(t, "real0", u.ID)
}
