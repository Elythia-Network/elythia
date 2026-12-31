package transfer_test

import (
	"context"
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type listEvent struct {
	listID, eventType, userID string
	withReplies               bool
}

// fakeListEvents records the published events. rows counts the memberships
// at the time of each event.
type fakeListEvents struct {
	repo   *testutil.MockUserListRepository
	events []listEvent
	rows   []int
}

func (f *fakeListEvents) PublishUserListEvent(listID, eventType string, body any) {
	ev := listEvent{listID: listID, eventType: eventType}
	switch b := body.(type) {
	case entity.UserLite:
		ev.userID = b.ID
	case map[string]any:
		ev.userID, _ = b["id"].(string)
		ev.withReplies, _ = b["withReplies"].(bool)
	}
	f.events = append(f.events, ev)
	f.rows = append(f.rows, len(f.repo.Members))
}

// TestImport_UserListsPublishesMembers tells the open list timelines about
// each member the import adds, after the row is written, and about nothing
// else.
func TestImport_UserListsPublishesMembers(t *testing.T) {
	deps, user, _, _, _, _ := newImporterDeps(t,
		[]byte("friends,carol@remote.example,withReplies=true\nfriends,bob\nfriends,carol@remote.example,withReplies=true\nfriends,ghost\n"))
	repo := deps.UserListRepo.(*testutil.MockUserListRepository)
	repo.AddMemberFn = duplicateRejectingAddMember(repo)
	pub := &fakeListEvents{repo: repo}
	imp := transfer.NewImporter(deps)
	imp.SetListMemberEvents(transfer.NewListMemberEvents(pub, entity.NewPacker(nil, entity.PackerDeps{})))

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportUserLists, "fid")
	require.NoError(t, err)
	require.Equal(t, 2, res.Applied)
	require.Len(t, repo.Members, 2)
	list := repo.Members[0].UserListID
	assert.Equal(t, []listEvent{
		{list, "userAdded", "carol", false},
		{list, "userUpdated", "carol", true},
		{list, "userAdded", "bob", false},
	}, pub.events)
	assert.Equal(t, []int{1, 1, 2}, pub.rows, "published after the row is written")
}

// TestImport_UserListsPublishesNothingWhenNotAdded covers the rows that end
// without a new membership.
func TestImport_UserListsPublishesNothingWhenNotAdded(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(*transfer.ImporterDeps, *testutil.MockUserListRepository)
	}{
		{"the list is full", func(d *transfer.ImporterDeps, _ *testutil.MockUserListRepository) {
			d.Policies = fixedListLimit(0)
		}},
		{"the insert fails", func(_ *transfer.ImporterDeps, r *testutil.MockUserListRepository) {
			r.AddMemberFn = func(*model.UserListMembership) error { return errors.New("connection reset") }
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps, user, _, _, _, _ := newImporterDeps(t, []byte("friends,bob,withReplies=true\n"))
			repo := deps.UserListRepo.(*testutil.MockUserListRepository)
			tt.setup(&deps, repo)
			pub := &fakeListEvents{repo: repo}
			deps.ListEvents = transfer.NewListMemberEvents(pub, entity.NewPacker(nil, entity.PackerDeps{}))

			res, err := transfer.NewImporter(deps).Import(context.Background(), user.ID, transfer.ImportUserLists, "fid")
			require.NoError(t, err)
			assert.Equal(t, 1, res.Skipped)
			assert.Empty(t, pub.events)
		})
	}
}

type fixedListLimit int

func (l fixedListLimit) GetUserPolicies(string) map[string]any {
	return map[string]any{"userEachUserListsLimit": int(l)}
}

// TestResolveAndApply_UserListPublishesMember covers the members that are
// added later by their own jobs.
func TestResolveAndApply_UserListPublishesMember(t *testing.T) {
	imp, deps, _, _, _ := newResolveImporter(t, &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}})
	pub := &fakeListEvents{repo: deps.UserListRepo.(*testutil.MockUserListRepository)}
	imp.SetListMemberEvents(transfer.NewListMemberEvents(pub, entity.NewPacker(nil, entity.PackerDeps{})))
	require.NoError(t, imp.ResolveAndApply(context.Background(), transfer.ResolveRequest{
		UserID: "alice", Type: transfer.ImportUserLists, Username: "dave", Host: "remote.example", ListID: "list1", WithReplies: true,
	}))
	assert.Equal(t, []listEvent{
		{"list1", "userAdded", "dave", false},
		{"list1", "userUpdated", "dave", true},
	}, pub.events)
}
