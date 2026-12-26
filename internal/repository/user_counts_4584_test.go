package repository

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// tracedSQL keeps the last statement. recordSQL のロガーは、Scan で読む文を拾えない。
type tracedSQL struct {
	logger.Interface
	sql string
}

func (r *tracedSQL) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	r.sql, _ = fc()
}

// 人数の更新は、まとめて 1 文で流す (#4584)。
func TestUserRepository_IncrementCountsForManyUsers(t *testing.T) {
	repo := NewUserRepository(testDB)
	for _, id := range []string{"u_inc1", "u_inc2", "u_inc3"} {
		insertTestUser(t, id, id)
		defer cleanupUser(t, id)
	}
	ids := []string{"u_inc2", "u_inc1", "u_inc_missing"}
	require.NoError(t, repo.IncrementFollowingCounts(ids, 5))
	require.NoError(t, repo.IncrementFollowingCounts(ids, -1))
	require.NoError(t, repo.IncrementFollowersCounts(ids, 3))
	require.NoError(t, repo.IncrementFollowersCounts(nil, 3))
	for id, want := range map[string][2]int{"u_inc1": {4, 3}, "u_inc2": {4, 3}, "u_inc3": {0, 0}} {
		u, err := repo.FindByID(id)
		require.NoError(t, err)
		assert.Equal(t, want, [2]int{u.FollowingCount, u.FollowersCount}, id)
	}
	require.Error(t, NewUserRepository(cancelledDB(t)).IncrementFollowersCounts(ids, 1))

	// 並行する更新とロックの順を揃える。順が決まらないと、デッドロックでまとまりごと失う。
	rec := &tracedSQL{Interface: logger.Discard}
	require.NoError(t, NewUserRepository(testDB.Session(&gorm.Session{Logger: rec})).IncrementFollowersCounts(ids, 0))
	assert.Regexp(t, `(?s)ORDER BY id\s+FOR NO KEY UPDATE`, rec.sql)
}
