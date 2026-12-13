package transfer_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	coreblocking "github.com/elythia-network/elythia/internal/core/blocking"
	corefederation "github.com/elythia-network/elythia/internal/core/federation"
	corefollowing "github.com/elythia-network/elythia/internal/core/following"
	"github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRemoteResolver struct {
	users map[string]*model.User
	err   error
	calls []string
}

func (f *fakeRemoteResolver) ResolveByUsernameHost(username, host string) (*model.User, error) {
	f.calls = append(f.calls, username+"@"+host)
	if f.err != nil {
		return nil, f.err
	}
	return f.users[username+"@"+host], nil
}

type fakeResolveQueue struct {
	reqs []transfer.ResolveRequest
	err  error
}

func (f *fakeResolveQueue) EnqueueImportResolve(req transfer.ResolveRequest) error {
	if f.err != nil {
		return f.err
	}
	f.reqs = append(f.reqs, req)
	return nil
}

type fakeProxyFollow struct{ ids []string }

func (f *fakeProxyFollow) EnqueueProxyFollow(ids []string) { f.ids = append(f.ids, ids...) }

// TestImport_RemoteUsersNotInDBAreQueued checks all four imports: a remote
// acct that is not in the database is queued once to be resolved, instead
// of being skipped (#4426).
func TestImport_RemoteUsersNotInDBAreQueued(t *testing.T) {
	tests := []struct {
		importType string
		prefix     string
		suffix     string
	}{
		{transfer.ImportFollowing, "", ",withReplies=true"},
		{transfer.ImportBlocking, "", ""},
		{transfer.ImportMuting, "", ""},
		{transfer.ImportUserLists, "friends,", ",withReplies=true"},
	}
	for _, tt := range tests {
		t.Run(tt.importType, func(t *testing.T) {
			body := tt.prefix + "carol@remote.example" + tt.suffix + "\n" +
				tt.prefix + "dave@remote.example" + tt.suffix + "\n" +
				tt.prefix + "@Dave@REMOTE.example" + tt.suffix + "\n" +
				tt.prefix + "ghost" + tt.suffix + "\n"
			deps, user, _, _, _, _ := newImporterDeps(t, []byte(body))
			q := &fakeResolveQueue{}
			imp := transfer.NewImporter(deps)
			imp.SetRemoteResolution(&fakeRemoteResolver{}, q)

			res, err := imp.Import(context.Background(), user.ID, tt.importType, "fid")
			require.NoError(t, err)
			assert.Equal(t, 4, res.Total)
			assert.Equal(t, 1, res.Applied, "carol is in the database")
			assert.Equal(t, 1, res.Deferred, "dave is queued once")
			assert.Equal(t, 2, res.Skipped, "the second dave row and the local ghost")

			require.Len(t, q.reqs, 1)
			req := q.reqs[0]
			assert.Equal(t, user.ID, req.UserID)
			assert.Equal(t, tt.importType, req.Type)
			assert.Equal(t, "dave", req.Username)
			assert.Equal(t, "remote.example", req.Host)
			if tt.importType == transfer.ImportUserLists {
				assert.NotEmpty(t, req.ListID)
			} else {
				assert.Empty(t, req.ListID)
			}
			assert.Equal(t, tt.suffix != "", req.WithReplies)
		})
	}
}

// TestImport_RemoteUsersNotInDBWithoutResolution keeps the old behavior when
// the resolver or the queue is not wired: the row is skipped.
func TestImport_RemoteUsersNotInDBWithoutResolution(t *testing.T) {
	deps, user, fs, _, _, _ := newImporterDeps(t, []byte("dave@remote.example\n"))
	q := &fakeResolveQueue{}
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(nil, q)

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportFollowing, "fid")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Skipped)
	assert.Zero(t, res.Deferred)
	assert.Empty(t, q.reqs)
	assert.Empty(t, fs.calls)
}

// TestImport_EnqueueFailureIsSkipped counts a row that could not be queued
// as skipped.
func TestImport_EnqueueFailureIsSkipped(t *testing.T) {
	deps, user, _, _, _, _ := newImporterDeps(t, []byte("dave@remote.example\n"))
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(&fakeRemoteResolver{}, &fakeResolveQueue{err: errors.New("redis down")})

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportBlocking, "fid")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Skipped)
	assert.Zero(t, res.Deferred)
}

// TestImport_DBErrorIsSkippedNotQueued does not queue a row whose lookup
// failed for a reason other than "not found".
func TestImport_DBErrorIsSkippedNotQueued(t *testing.T) {
	deps, user, _, _, _, _ := newImporterDeps(t, []byte("dave@remote.example\n"))
	deps.UserRepo.(*testutil.MockUserRepository).FindByUsernameLowerFn = func(string, *string) (*model.User, error) {
		return nil, errors.New("connection reset")
	}
	q := &fakeResolveQueue{}
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(&fakeRemoteResolver{}, q)

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportMuting, "fid")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Skipped)
	assert.Empty(t, q.reqs)
}

// TestImport_IDNHosts reads rows whose host is written in Unicode: the own
// host is matched in punycode on both sides, and a remote host is found in
// the database.
func TestImport_IDNHosts(t *testing.T) {
	self := "例え.テスト"
	remote := "リモート.テスト"
	remotePuny := idnhost.Puny(remote)
	require.NotEqual(t, remote, remotePuny)

	deps, user, fs, _, _, _ := newImporterDeps(t, []byte("bob@"+self+"\nerin@"+remote+"\n"))
	deps.SelfHost = idnhost.Puny(self)
	deps.UserRepo.(*testutil.MockUserRepository).Users["erin"] = &model.User{
		ID: "erin", Username: "erin", UsernameLower: "erin", Host: &remotePuny,
	}
	q := &fakeResolveQueue{}
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(&fakeRemoteResolver{}, q)

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportFollowing, "fid")
	require.NoError(t, err)
	assert.Equal(t, 2, res.Applied)
	assert.Empty(t, q.reqs)
	assert.Equal(t, [][2]string{{"alice", "bob"}, {"alice", "erin"}}, fs.calls)
}

// TestImport_QueuedIDNHostIsPunycode queues the host in punycode.
func TestImport_QueuedIDNHostIsPunycode(t *testing.T) {
	remote := "リモート.テスト"
	deps, user, _, _, _, _ := newImporterDeps(t, []byte("dave@"+remote+"\n"))
	q := &fakeResolveQueue{}
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(&fakeRemoteResolver{}, q)

	_, err := imp.Import(context.Background(), user.ID, transfer.ImportBlocking, "fid")
	require.NoError(t, err)
	require.Len(t, q.reqs, 1)
	assert.Equal(t, idnhost.Puny(remote), q.reqs[0].Host)
}

// TestImport_UserLists_MembershipLikeAddMember records the owner and
// withReplies on the membership and follows a remote member with the proxy
// account, as upstream UserListService.addMember does.
func TestImport_UserLists_MembershipLikeAddMember(t *testing.T) {
	deps, user, _, _, _, _ := newImporterDeps(t,
		[]byte("friends,carol@remote.example,withReplies=true\nfriends,bob\nfriends,alice\nfriends,bob\n"))
	pf := &fakeProxyFollow{}
	deps.ListProxyFollow = pf
	listRepo := deps.UserListRepo.(*testutil.MockUserListRepository)
	listRepo.AddMemberFn = duplicateRejectingAddMember(listRepo)
	imp := transfer.NewImporter(deps)

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportUserLists, "fid")
	require.NoError(t, err)
	assert.Equal(t, 3, res.Applied, "carol, bob and the importing user herself")
	assert.Equal(t, 1, res.Skipped, "bob twice")

	byUser := map[string]*model.UserListMembership{}
	for _, m := range listRepo.Members {
		byUser[m.UserID] = m
	}
	require.Contains(t, byUser, "carol")
	require.NotNil(t, byUser["carol"].UserListUserID)
	assert.Equal(t, user.ID, *byUser["carol"].UserListUserID)
	assert.True(t, byUser["carol"].WithReplies)
	assert.False(t, byUser["bob"].WithReplies)
	assert.Contains(t, byUser, "alice", "the owner can be on her own list")
	assert.Equal(t, []string{"carol"}, pf.ids, "only the remote member is proxy-followed")
}

func duplicateRejectingAddMember(repo *testutil.MockUserListRepository) func(*model.UserListMembership) error {
	return func(m *model.UserListMembership) error {
		for _, e := range repo.Members {
			if e.UserListID == m.UserListID && e.UserID == m.UserID {
				return repository.ErrUserListDuplicateMember
			}
		}
		repo.Members = append(repo.Members, m)
		return nil
	}
}

func newResolveImporter(t *testing.T, resolver *fakeRemoteResolver) (*transfer.Importer, transfer.ImporterDeps, *fakeFollowingService, *fakeBlockingService, *fakeMutingService) {
	t.Helper()
	deps, _, fs, bs, ms, _ := newImporterDeps(t, nil)
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(resolver, &fakeResolveQueue{})
	return imp, deps, fs, bs, ms
}

func daveUser() *model.User {
	h := "remote.example"
	return &model.User{ID: "dave", Username: "dave", UsernameLower: "dave", Host: &h}
}

// TestResolveAndApply_AppliesEachType resolves the queued user and applies
// the row of each import type.
func TestResolveAndApply_AppliesEachType(t *testing.T) {
	resolver := &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}}
	imp, deps, fs, bs, ms := newResolveImporter(t, resolver)
	pf := &fakeProxyFollow{}
	imp.SetListProxyFollow(pf)
	ctx := context.Background()
	base := transfer.ResolveRequest{UserID: "alice", Username: "dave", Host: "remote.example"}

	req := base
	req.Type, req.WithReplies = transfer.ImportFollowing, true
	require.NoError(t, imp.ResolveAndApply(ctx, req))
	assert.Equal(t, [][2]string{{"alice", "dave"}}, fs.calls)
	assert.Equal(t, transfer.FollowOptions{WithReplies: true, Silent: true}, fs.lastOpts)

	req = base
	req.Type = transfer.ImportBlocking
	require.NoError(t, imp.ResolveAndApply(ctx, req))
	assert.Equal(t, [][2]string{{"alice", "dave"}}, bs.calls)

	req = base
	req.Type = transfer.ImportMuting
	require.NoError(t, imp.ResolveAndApply(ctx, req))
	assert.Equal(t, [][2]string{{"alice", "dave"}}, ms.calls)

	req = base
	req.Type, req.ListID, req.WithReplies = transfer.ImportUserLists, "list1", true
	require.NoError(t, imp.ResolveAndApply(ctx, req))
	members := deps.UserListRepo.(*testutil.MockUserListRepository).Members
	require.Len(t, members, 1)
	assert.Equal(t, "list1", members[0].UserListID)
	assert.Equal(t, "dave", members[0].UserID)
	assert.True(t, members[0].WithReplies)
	require.NotNil(t, members[0].UserListUserID)
	assert.Equal(t, "alice", *members[0].UserListUserID)
	assert.Equal(t, []string{"dave"}, pf.ids)

	assert.Equal(t, []string{"dave@remote.example", "dave@remote.example", "dave@remote.example", "dave@remote.example"}, resolver.calls)
}

// TestResolveAndApply_ResolveFailures separates failures that will not
// change from transient ones.
func TestResolveAndApply_ResolveFailures(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		permanent bool
	}{
		{"webfinger 404", fmt.Errorf("webfinger lookup: %w", &activitypub.WebFingerStatusError{StatusCode: 404}), true},
		{"host not allowed", corefederation.ErrRemoteUserHostNotAllowed, true},
		{"webfinger 503", fmt.Errorf("webfinger lookup: %w", &activitypub.WebFingerStatusError{StatusCode: 503}), false},
		{"network", errors.New("dial tcp: i/o timeout"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			imp, _, fs, _, _ := newResolveImporter(t, &fakeRemoteResolver{err: tt.err})
			err := imp.ResolveAndApply(context.Background(), transfer.ResolveRequest{
				UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "remote.example",
			})
			require.Error(t, err)
			assert.ErrorIs(t, err, tt.err)
			assert.Equal(t, tt.permanent, errors.Is(err, transfer.ErrPermanent))
			assert.Empty(t, fs.calls)
		})
	}
}

// TestResolveAndApply_NilUserIsPermanent ends a request whose resolution
// returned no user.
func TestResolveAndApply_NilUserIsPermanent(t *testing.T) {
	imp, _, _, _, _ := newResolveImporter(t, &fakeRemoteResolver{})
	err := imp.ResolveAndApply(context.Background(), transfer.ResolveRequest{
		UserID: "alice", Type: transfer.ImportMuting, Username: "dave", Host: "remote.example",
	})
	assert.ErrorIs(t, err, transfer.ErrPermanent)
}

// TestResolveAndApply_ApplyOutcomes treats an existing relation and the
// importing user as success and any other apply error as permanent.
func TestResolveAndApply_ApplyOutcomes(t *testing.T) {
	req := transfer.ResolveRequest{UserID: "alice", Username: "dave", Host: "remote.example"}

	t.Run("already following", func(t *testing.T) {
		imp, _, fs, _, _ := newResolveImporter(t, &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}})
		fs.err = corefollowing.ErrAlreadyFollowing
		r := req
		r.Type = transfer.ImportFollowing
		assert.NoError(t, imp.ResolveAndApply(context.Background(), r))
	})
	t.Run("already blocking", func(t *testing.T) {
		imp, _, _, bs, _ := newResolveImporter(t, &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}})
		bs.err = coreblocking.ErrAlreadyBlocking
		r := req
		r.Type = transfer.ImportBlocking
		assert.NoError(t, imp.ResolveAndApply(context.Background(), r))
	})
	t.Run("blocked by the target", func(t *testing.T) {
		imp, _, fs, _, _ := newResolveImporter(t, &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}})
		fs.err = corefollowing.ErrBlocked
		r := req
		r.Type = transfer.ImportFollowing
		err := imp.ResolveAndApply(context.Background(), r)
		assert.ErrorIs(t, err, transfer.ErrPermanent)
		assert.ErrorIs(t, err, corefollowing.ErrBlocked)
	})
	t.Run("resolves to the importing user", func(t *testing.T) {
		alice := &model.User{ID: "alice", Username: "alice", UsernameLower: "alice"}
		imp, _, _, _, ms := newResolveImporter(t, &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": alice}})
		r := req
		r.Type = transfer.ImportMuting
		assert.NoError(t, imp.ResolveAndApply(context.Background(), r))
		assert.Empty(t, ms.calls)
	})
}

// TestResolveAndApply_ImportingUser ends the request when the importing user
// is gone and retries when it could not be read.
func TestResolveAndApply_ImportingUser(t *testing.T) {
	req := transfer.ResolveRequest{UserID: "alice", Type: transfer.ImportBlocking, Username: "dave", Host: "remote.example"}

	t.Run("missing", func(t *testing.T) {
		imp, _, _, _, _ := newResolveImporter(t, &fakeRemoteResolver{})
		r := req
		r.UserID = "ghost"
		assert.ErrorIs(t, imp.ResolveAndApply(context.Background(), r), transfer.ErrPermanent)
	})
	t.Run("deleted", func(t *testing.T) {
		imp, deps, _, bs, _ := newResolveImporter(t, &fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}})
		deps.UserRepo.(*testutil.MockUserRepository).Users["alice"].IsDeleted = true
		assert.ErrorIs(t, imp.ResolveAndApply(context.Background(), req), transfer.ErrPermanent)
		assert.Empty(t, bs.calls)
	})
	t.Run("db error", func(t *testing.T) {
		imp, deps, _, _, _ := newResolveImporter(t, &fakeRemoteResolver{})
		deps.UserRepo.(*testutil.MockUserRepository).FindErr = errors.New("connection reset")
		err := imp.ResolveAndApply(context.Background(), req)
		require.Error(t, err)
		assert.NotErrorIs(t, err, transfer.ErrPermanent)
	})
	t.Run("missing fields", func(t *testing.T) {
		imp, _, _, _, _ := newResolveImporter(t, &fakeRemoteResolver{})
		r := req
		r.Host = ""
		assert.ErrorIs(t, imp.ResolveAndApply(context.Background(), r), transfer.ErrPermanent)
	})
	t.Run("resolver not wired", func(t *testing.T) {
		deps, _, _, _, _, _ := newImporterDeps(t, nil)
		imp := transfer.NewImporter(deps)
		assert.ErrorIs(t, imp.ResolveAndApply(context.Background(), req), transfer.ErrPermanent)
	})
}

// TestImport_AcctLinesReadTheFirstField reads only the first field of a
// block or mute row, as upstream does (`line.split(',')[0]`), so Mastodon's
// two-column mute export is understood.
func TestImport_AcctLinesReadTheFirstField(t *testing.T) {
	for _, importType := range []string{transfer.ImportBlocking, transfer.ImportMuting} {
		t.Run(importType, func(t *testing.T) {
			deps, user, _, bs, ms, _ := newImporterDeps(t, []byte("carol@remote.example,true\ndave@remote.example,false\n"))
			q := &fakeResolveQueue{}
			imp := transfer.NewImporter(deps)
			imp.SetRemoteResolution(&fakeRemoteResolver{}, q)

			res, err := imp.Import(context.Background(), user.ID, importType, "fid")
			require.NoError(t, err)
			assert.Equal(t, 1, res.Applied)
			assert.Equal(t, 1, res.Deferred)
			calls := bs.calls
			if importType == transfer.ImportMuting {
				calls = ms.calls
			}
			assert.Equal(t, [][2]string{{"alice", "carol"}}, calls)
			require.Len(t, q.reqs, 1)
			assert.Equal(t, "remote.example", q.reqs[0].Host)
		})
	}
}

// TestImport_UserLists_StopsAtTheMemberLimit applies the owner's
// userEachUserListsLimit, as upstream UserListService.addMember does.
func TestImport_UserLists_StopsAtTheMemberLimit(t *testing.T) {
	deps, user, _, _, _, _ := newImporterDeps(t, []byte("friends,bob\nfriends,carol@remote.example\nfriends,alice\n"))
	deps.Policies = fakePolicies{"userEachUserListsLimit": float64(2)}
	imp := transfer.NewImporter(deps)

	res, err := imp.Import(context.Background(), user.ID, transfer.ImportUserLists, "fid")
	require.NoError(t, err)
	assert.Equal(t, 2, res.Applied)
	assert.Equal(t, 1, res.Skipped)
	assert.Len(t, deps.UserListRepo.(*testutil.MockUserListRepository).Members, 2)
}

// TestResolveAndApply_ListLimitIsPermanent ends a queued list row whose list
// is full.
func TestResolveAndApply_ListLimitIsPermanent(t *testing.T) {
	deps, _, _, _, _, _ := newImporterDeps(t, nil)
	deps.Policies = fakePolicies{"userEachUserListsLimit": float64(0)}
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(&fakeRemoteResolver{users: map[string]*model.User{"dave@remote.example": daveUser()}}, &fakeResolveQueue{})
	err := imp.ResolveAndApply(context.Background(), transfer.ResolveRequest{
		UserID: "alice", Type: transfer.ImportUserLists, ListID: "list1", Username: "dave", Host: "remote.example",
	})
	assert.ErrorIs(t, err, transfer.ErrPermanent)
	assert.Empty(t, deps.UserListRepo.(*testutil.MockUserListRepository).Members)
}

type fakePolicies map[string]any

func (f fakePolicies) GetUserPolicies(string) map[string]any { return f }

// TestResolveAndApply_UnknownTypeDoesNotResolve ends a job of an unknown
// type without asking the remote server.
func TestResolveAndApply_UnknownTypeDoesNotResolve(t *testing.T) {
	resolver := &fakeRemoteResolver{}
	imp, _, _, _, _ := newResolveImporter(t, resolver)
	err := imp.ResolveAndApply(context.Background(), transfer.ResolveRequest{
		UserID: "alice", Type: transfer.ImportAntennas, Username: "dave", Host: "remote.example",
	})
	assert.ErrorIs(t, err, transfer.ErrPermanent)
	assert.ErrorIs(t, err, transfer.ErrUnsupportedType)
	assert.Empty(t, resolver.calls)
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// netTimeout is a timeout as net/http returns it for an outbound request.
func netTimeout() error {
	return &url.Error{Op: "Get", URL: "https://slow.example/.well-known/webfinger", Err: timeoutErr{}}
}

// TestResolveAndApply_RemembersDomainsThatTimedOut does not ask a domain
// again while it is remembered as timed out: the job is put back until the
// memo ends (HostBackoffError), and a subdomain of the same registrable
// domain counts as the same.
func TestResolveAndApply_RemembersDomainsThatTimedOut(t *testing.T) {
	resolver := &fakeRemoteResolver{err: fmt.Errorf("webfinger lookup: %w", netTimeout())}
	imp, _, _, _, _ := newResolveImporter(t, resolver)
	req := transfer.ResolveRequest{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "a.slow.example"}

	before := time.Now()
	err := imp.ResolveAndApply(context.Background(), req)
	require.Error(t, err)
	assert.NotErrorIs(t, err, transfer.ErrPermanent)
	var backoff *transfer.HostBackoffError
	assert.False(t, errors.As(err, &backoff), "the first timeout is an ordinary transient failure")

	req.Username, req.Host = "erin", "b.slow.example:8443"
	err = imp.ResolveAndApply(context.Background(), req)
	require.ErrorAs(t, err, &backoff)
	assert.NotErrorIs(t, err, transfer.ErrPermanent)
	assert.WithinDuration(t, before.Add(10*time.Minute), backoff.Until, 5*time.Second)
	assert.Equal(t, []string{"dave@a.slow.example"}, resolver.calls, "the second acct on the domain is not resolved")

	req.Host = "other.example"
	_ = imp.ResolveAndApply(context.Background(), req)
	assert.Equal(t, []string{"dave@a.slow.example", "erin@other.example"}, resolver.calls, "other domains are still asked")
}

// TestResolveAndApply_DropsRowsThatWaitedTooLong ends a row that keeps being
// put back for more than a day.
func TestResolveAndApply_DropsRowsThatWaitedTooLong(t *testing.T) {
	resolver := &fakeRemoteResolver{err: fmt.Errorf("webfinger lookup: %w", netTimeout())}
	imp, _, _, _, _ := newResolveImporter(t, resolver)
	req := transfer.ResolveRequest{UserID: "alice", Type: transfer.ImportMuting, Username: "dave", Host: "slow.example"}
	_ = imp.ResolveAndApply(context.Background(), req)

	req.QueuedAt = time.Now().Add(-23 * time.Hour)
	var backoff *transfer.HostBackoffError
	require.ErrorAs(t, imp.ResolveAndApply(context.Background(), req), &backoff)

	req.QueuedAt = time.Now().Add(-25 * time.Hour)
	assert.ErrorIs(t, imp.ResolveAndApply(context.Background(), req), transfer.ErrPermanent)
	assert.Len(t, resolver.calls, 1)
}

// TestResolveAndApply_UsesTheDatabaseFirst applies a queued row whose user
// reached the database meanwhile, without asking the (unreachable) server.
func TestResolveAndApply_UsesTheDatabaseFirst(t *testing.T) {
	resolver := &fakeRemoteResolver{err: fmt.Errorf("webfinger lookup: %w", netTimeout())}
	imp, deps, fs, _, _ := newResolveImporter(t, resolver)
	deps.UserRepo.(*testutil.MockUserRepository).Users["dave"] = daveUser()

	require.NoError(t, imp.ResolveAndApply(context.Background(), transfer.ResolveRequest{
		UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "remote.example",
	}))
	assert.Equal(t, [][2]string{{"alice", "dave"}}, fs.calls)
	assert.Empty(t, resolver.calls)
}

// TestResolveAndApply_LocalDeadlinesAreNotRemembered does not remember a
// domain for a deadline that is not a network timeout.
func TestResolveAndApply_LocalDeadlinesAreNotRemembered(t *testing.T) {
	resolver := &fakeRemoteResolver{err: fmt.Errorf("lookup: %w", context.DeadlineExceeded)}
	imp, _, _, _, _ := newResolveImporter(t, resolver)
	req := transfer.ResolveRequest{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "remote.example"}
	_ = imp.ResolveAndApply(context.Background(), req)
	req.Username = "erin"
	_ = imp.ResolveAndApply(context.Background(), req)
	assert.Len(t, resolver.calls, 2)
}

// TestImport_QueuedRowsCarryTheTime records when a row was queued.
func TestImport_QueuedRowsCarryTheTime(t *testing.T) {
	deps, user, _, _, _, _ := newImporterDeps(t, []byte("dave@remote.example\n"))
	q := &fakeResolveQueue{}
	imp := transfer.NewImporter(deps)
	imp.SetRemoteResolution(&fakeRemoteResolver{}, q)
	before := time.Now()
	_, err := imp.Import(context.Background(), user.ID, transfer.ImportFollowing, "fid")
	require.NoError(t, err)
	require.Len(t, q.reqs, 1)
	assert.WithinDuration(t, before, q.reqs[0].QueuedAt, 5*time.Second)
}

// TestResolveAndApply_OtherFailuresAreNotRemembered asks the host again after
// a failure that was not a timeout.
func TestResolveAndApply_OtherFailuresAreNotRemembered(t *testing.T) {
	resolver := &fakeRemoteResolver{err: fmt.Errorf("webfinger lookup: %w", &activitypub.WebFingerStatusError{StatusCode: 503})}
	imp, _, _, _, _ := newResolveImporter(t, resolver)
	req := transfer.ResolveRequest{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "busy.example"}
	_ = imp.ResolveAndApply(context.Background(), req)
	req.Username = "erin"
	_ = imp.ResolveAndApply(context.Background(), req)
	assert.Equal(t, []string{"dave@busy.example", "erin@busy.example"}, resolver.calls)
}

// TestResolveAndApply_IPHostsAreRememberedAlone keeps an IP address as its
// own key: unrelated addresses that share the last octets are still asked.
func TestResolveAndApply_IPHostsAreRememberedAlone(t *testing.T) {
	resolver := &fakeRemoteResolver{err: fmt.Errorf("webfinger lookup: %w", netTimeout())}
	imp, _, _, _, _ := newResolveImporter(t, resolver)
	req := transfer.ResolveRequest{UserID: "alice", Type: transfer.ImportFollowing, Username: "dave", Host: "203.0.113.5"}
	_ = imp.ResolveAndApply(context.Background(), req)
	req.Host = "198.51.113.5"
	_ = imp.ResolveAndApply(context.Background(), req)
	req.Host = "[2001:db8::1]:8443"
	_ = imp.ResolveAndApply(context.Background(), req)
	req.Host = "[2001:db8::2]:8443"
	_ = imp.ResolveAndApply(context.Background(), req)
	assert.Len(t, resolver.calls, 4)

	req.Host = "203.0.113.5:443"
	var backoff *transfer.HostBackoffError
	assert.ErrorAs(t, imp.ResolveAndApply(context.Background(), req), &backoff, "the same address is remembered")
}
