package server

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingFollowingRepo counts the reads behind one snapshot.
type countingFollowingRepo struct {
	*testutil.MockFollowingRepository
	pages, snapshots int
	err              error
}

func (r *countingFollowingRepo) ListFollowing(userID string, limit, offset int) ([]*model.Following, error) {
	r.pages++
	return r.MockFollowingRepository.ListFollowing(userID, limit, offset)
}

func (r *countingFollowingRepo) ListFolloweeReplyFlags(followerID string, limit int) (map[string]bool, error) {
	r.snapshots++
	if r.err != nil {
		return nil, r.err
	}
	return r.MockFollowingRepository.ListFolloweeReplyFlags(followerID, limit)
}

// The snapshot is read on every stream connection and every follow change, so
// it must take one read however many users are followed.
func TestFollowingSnapshotAdapter_ReadsOnce(t *testing.T) {
	repo := &countingFollowingRepo{MockFollowingRepository: testutil.NewMockFollowingRepository()}
	for i := range 500 {
		require.NoError(t, repo.Create(&model.Following{
			ID: fmt.Sprintf("f%03d", i), FollowerID: "me", FolloweeID: fmt.Sprintf("u%03d", i), WithReplies: i%2 == 0,
		}))
	}
	a := &followingSnapshotAdapter{repo: repo}

	snap := a.FollowingSnapshotForUser("me")
	assert.Len(t, snap, 500)
	assert.True(t, snap["u000"])
	assert.False(t, snap["u499"])
	assert.Contains(t, snap, "u499")
	assert.Equal(t, 1, repo.snapshots)
	assert.Zero(t, repo.pages)

	assert.Nil(t, a.FollowingSnapshotForUser(""))
	repo.err = errors.New("db down")
	assert.Equal(t, map[string]bool{}, a.FollowingSnapshotForUser("me"))
}
