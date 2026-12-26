package chat_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/activitypub"
	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roomMessageCountingRepo struct {
	repository.ChatRepository
	listMembersCalls    int
	failListMembersCall int
}

func (r *roomMessageCountingRepo) ListMembersByRoom(roomID string) ([]*model.ChatRoomMembership, error) {
	r.listMembersCalls++
	if r.listMembersCalls == r.failListMembersCall {
		return nil, errors.New("synthetic membership lookup failure")
	}
	return r.ChatRepository.ListMembersByRoom(roomID)
}

func newRoomMessageMembersFixture(t *testing.T, failListMembersCall int) (*corechat.Service, *roomMessageCountingRepo, *fakeAPDeliverer) {
	t.Helper()
	baseRepo := testutil.NewMockChatRepository()
	countingRepo := &roomMessageCountingRepo{
		ChatRepository:      baseRepo,
		failListMembersCall: failListMembersCall,
	}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := corechat.NewService(countingRepo, idGen, nil, nil, nil)

	userRepo := testutil.NewMockUserRepository()
	remoteHost := "remote.example"
	remoteURI := "https://remote.example/users/remote"
	userRepo.Users["owner"] = &model.User{ID: "owner", Username: "owner"}
	userRepo.Users["sender"] = &model.User{ID: "sender", Username: "sender", FederationStatus: model.FederationStatusOn}
	userRepo.Users["remote"] = &model.User{ID: "remote", Username: "remote", Host: &remoteHost, URI: &remoteURI}
	urls := activitypub.NewURLBuilder("https://local.example")
	deliverer := &fakeAPDeliverer{}
	svc.SetAPDelivery(userRepo, activitypub.NewRenderer(urls), urls, deliverer)
	svc.SetMainStreamPublisher(&stubMainPublisher{})

	baseRepo.Rooms["room1"] = &model.ChatRoom{ID: "room1", Name: "General", OwnerID: "owner"}
	baseRepo.Memberships["sender:room1"] = &model.ChatRoomMembership{UserID: "sender", RoomID: "room1"}
	baseRepo.Memberships["remote:room1"] = &model.ChatRoomMembership{UserID: "remote", RoomID: "room1"}
	return svc, countingRepo, deliverer
}

func TestCreateMessageToRoom_ReusesStreamMemberSnapshotForAP(t *testing.T) {
	svc, repo, deliverer := newRoomMessageMembersFixture(t, 0)
	_, err := svc.CreateMessageToRoom(context.Background(), "sender", "room1", "hello", "")
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listMembersCalls, "AP delivery should reuse the successful stream membership lookup")
	assert.Equal(t, 1, deliverer.called)
	assert.Contains(t, string(deliverer.lastBody), "https://remote.example/users/remote")
}

func TestCreateMessageToRoom_RetriesAPMemberLookupAfterStreamFailure(t *testing.T) {
	svc, repo, deliverer := newRoomMessageMembersFixture(t, 1)
	_, err := svc.CreateMessageToRoom(context.Background(), "sender", "room1", "hello", "")
	require.NoError(t, err)
	assert.Equal(t, 2, repo.listMembersCalls, "AP delivery must perform its own lookup when the stream lookup fails")
	assert.Equal(t, 1, deliverer.called)
	assert.Contains(t, string(deliverer.lastBody), "https://remote.example/users/remote")
}

// メンバーが増えても、利用者を引く回数は増えない (#4585)。
func TestCreateMessageToRoom_LoadsMembersAtOnce(t *testing.T) {
	calls, bulk := map[int]int{}, 0
	for _, size := range []int{2, 20} {
		svc, chatRepo, users, deliverer := newInvitationService(t)
		counting := &roomMessageBenchmarkUserRepo{UserRepository: users}
		urls := activitypub.NewURLBuilder("https://local.example")
		svc.SetAPDelivery(counting, activitypub.NewRenderer(urls), urls, deliverer)
		users.Users["owner"] = &model.User{ID: "owner", Username: "owner", FederationStatus: model.FederationStatusOn}
		require.NoError(t, chatRepo.CreateRoom(&model.ChatRoom{ID: "room", Name: "r", OwnerID: "owner"}))
		host := "remote.example"
		for i := range size {
			uid := fmt.Sprintf("m%02d", i)
			uri := "https://remote.example/users/" + uid
			users.Users[uid] = &model.User{ID: uid, Username: uid, Host: &host, URI: &uri}
			require.NoError(t, chatRepo.CreateMembership(&model.ChatRoomMembership{ID: "mem" + uid, UserID: uid, RoomID: "room", User: users.Users[uid]}))
		}
		_, err := svc.CreateMessageToRoom(context.Background(), "owner", "room", "hi", "")
		require.NoError(t, err)
		assert.Equal(t, size, deliverer.called)
		calls[size] = counting.findByIDCalls
		bulk += counting.findManyCalls
	}
	assert.Equal(t, calls[2], calls[20])
	assert.Zero(t, bulk, "the rows loaded with the membership are used")
}
