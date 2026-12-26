package following_test

import (
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/core/following"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingReloadPublisher records which users were notified (#2400).
type recordingReloadPublisher struct{ users []string }

func (r *recordingReloadPublisher) PublishFollowingReload(userID string) {
	r.users = append(r.users, userID)
}

// 変わるのは follower 側の snapshot (自分が誰を follow しているか)。followee の
// followingSnapshot は変わらない。
func TestFollow_PublishesReloadForFollower(t *testing.T) {
	svc, userRepo, _, _ := newSvc(t)
	addUser(t, userRepo, "alice", false)
	addUser(t, userRepo, "bob", false)
	pub := &recordingReloadPublisher{}
	svc.SetRelationReloadPublisher(pub)

	_, err := svc.Follow("alice", "bob", following.FollowOptions{})
	require.NoError(t, err)

	assert.Equal(t, []string{"alice"}, pub.users, "通知先は follower")
}

func TestUnfollow_PublishesReloadForFollower(t *testing.T) {
	svc, userRepo, _, _ := newSvc(t)
	addUser(t, userRepo, "alice", false)
	addUser(t, userRepo, "bob", false)
	_, err := svc.Follow("alice", "bob", following.FollowOptions{})
	require.NoError(t, err)

	pub := &recordingReloadPublisher{}
	svc.SetRelationReloadPublisher(pub)
	require.NoError(t, svc.Unfollow("alice", "bob"))

	assert.Equal(t, []string{"alice"}, pub.users)
}

// **承認制アカウントの経路。** Follow() だけに通知を置くと、AcceptRequest で
// 成立した following が反映されない。設計時のリストから漏れていた箇所。
func TestAcceptRequest_PublishesReloadForFollower(t *testing.T) {
	svc, userRepo, _, _ := newSvc(t)
	addUser(t, userRepo, "alice", false)
	addUser(t, userRepo, "bob", true) // locked = 承認制
	_, err := svc.Follow("alice", "bob", following.FollowOptions{})
	require.NoError(t, err)

	pub := &recordingReloadPublisher{}
	svc.SetRelationReloadPublisher(pub)
	require.NoError(t, svc.AcceptRequest("bob", "alice"))

	assert.Equal(t, []string{"alice"}, pub.users,
		"承認で following が成立するのは follower 側")
}

// withReplies は接続が持つフォローの一覧に入るので、変えたら取り直させる。notify は
// 入らないので、notify だけの更新では知らせない。
func TestUpdateRelation_PublishesReloadOnlyForWithReplies(t *testing.T) {
	updateErr := errors.New("update failed")
	cases := []struct {
		name   string
		fields map[string]any
		err    error
		want   []string
	}{
		{name: "withReplies", fields: map[string]any{"withReplies": true}, want: []string{"alice"}},
		{name: "withReplies false with notify", fields: map[string]any{"withReplies": false, "notify": "normal"}, want: []string{"alice"}},
		{name: "notify only", fields: map[string]any{"notify": "normal"}},
		{name: "nothing to update", fields: map[string]any{}},
		{name: "write failed", fields: map[string]any{"withReplies": true}, err: updateErr},
	}
	calls := map[string]func(*following.Service, map[string]any) error{
		"UpdateRelation": func(s *following.Service, f map[string]any) error {
			return s.UpdateRelation("alice", "bob", f)
		},
		"UpdateAllByFollower": func(s *following.Service, f map[string]any) error {
			return s.UpdateAllByFollower("alice", f)
		},
	}
	for method, call := range calls {
		for _, tc := range cases {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				repo := &updateStubRepo{MockFollowingRepository: testutil.NewMockFollowingRepository(), err: tc.err}
				idGen, err := id.NewGenerator("aidx")
				require.NoError(t, err)
				svc := following.NewService(testutil.NewMockUserRepository(), repo, testutil.NewMockFollowRequestRepository(), idGen, nil, nil, nil, nil)
				pub := &recordingReloadPublisher{}
				svc.SetRelationReloadPublisher(pub)
				assert.ErrorIs(t, call(svc, tc.fields), tc.err)
				assert.Equal(t, tc.want, pub.users)
			})
		}
	}
}

// updateStubRepo returns err from both update methods.
type updateStubRepo struct {
	*testutil.MockFollowingRepository
	err error
}

func (r *updateStubRepo) UpdateRelation(string, string, map[string]any) error { return r.err }

func (r *updateStubRepo) UpdateAllByFollower(string, map[string]any) error { return r.err }

// publisher 未配線でも動く。
func TestFollow_WithoutPublisher(t *testing.T) {
	svc, userRepo, _, _ := newSvc(t)
	addUser(t, userRepo, "alice", false)
	addUser(t, userRepo, "bob", false)

	_, err := svc.Follow("alice", "bob", following.FollowOptions{})
	assert.NoError(t, err)
}

var _ following.RelationReloadPublisher = (*recordingReloadPublisher)(nil)
