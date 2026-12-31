package channels

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/stream"
	"github.com/elythia-network/elythia/internal/testutil"
)

// channelBus delivers what is published to topic to one open channel.
type channelBus struct {
	topic string
	ch    stream.Channel
}

func (b *channelBus) Publish(_ context.Context, topic string, payload any) error {
	raw, err := json.Marshal(payload)
	if err == nil && topic == b.topic {
		b.ch.OnRedisEvent(raw)
	}
	return err
}

type importFile string

func (f importFile) Fetch(string) (*model.DriveFile, []byte, error) {
	owner := "alice"
	return &model.DriveFile{UserID: &owner}, []byte(f), nil
}

// An open list timeline must use the withReplies of the members a list import
// adds, without subscribing again.
func TestUserList_ImportedMembersKeepWithReplies(t *testing.T) {
	users, lists := testutil.NewMockUserRepository(), testutil.NewMockUserListRepository()
	for _, name := range []string{"alice", "bob", "carol"} {
		users.Users[name] = &model.User{ID: name, Username: name, UsernameLower: name}
	}
	require.NoError(t, lists.Create(&model.UserList{ID: "l1", UserID: "alice", Name: "friends"}))
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)

	ctx := newCtx(&model.User{ID: "alice"})
	ch := NewUserListFactory(lists).New(ctx)
	require.NoError(t, ch.Init(json.RawMessage(`{"listId":"l1"}`)))
	defer ch.Dispose()
	require.False(t, deliversReplyOf(ctx, ch, "carol"))

	imp := transfer.NewImporter(transfer.ImporterDeps{
		UserRepo: users, UserListRepo: lists, IDGen: gen,
		Drive: importFile("friends,bob\nfriends,carol,withReplies=true\n"),
	})
	pub := stream.NewUserListStreamPublisher(&channelBus{topic: "userListStream:l1", ch: ch})
	imp.SetListMemberEvents(transfer.NewListMemberEvents(pub, entity.NewPacker(nil, entity.PackerDeps{})))
	res, err := imp.Import(context.Background(), "alice", transfer.ImportUserLists, "f1")
	require.NoError(t, err)
	require.Equal(t, 2, res.Applied)

	assert.Equal(t, []string{"userAdded", "userAdded"}, ctx.sentType, "the client hears about each member once")
	assert.True(t, deliversReplyOf(ctx, ch, "carol"))
	assert.False(t, deliversReplyOf(ctx, ch, "bob"))
}
