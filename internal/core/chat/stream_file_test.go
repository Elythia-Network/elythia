package chat_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// newFileSvc is newSvc with an entity packer and a main stream, and one drive
// file ("file_x") that the repository knows.
func newFileSvc(t *testing.T) (*corechat.Service, *testutil.MockChatRepository, *capturePublisher, *stubMainPublisher) {
	t.Helper()
	repo := newFakeRepo()
	repo.Files = map[string]*model.DriveFile{
		"file_x": {ID: "file_x", Name: "photo.png", Type: "image/png", URL: "https://media.example/photo.png"},
	}
	pub := &capturePublisher{}
	main := &stubMainPublisher{}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := corechat.NewService(repo, idGen, entity.NewPacker(nil, entity.PackerDeps{}), nil, nil)
	svc.SetStreamingPublisher(pub)
	svc.SetMainStreamPublisher(main)
	users := testutil.NewMockUserRepository()
	for _, u := range []string{"alice", "bob", "carol"} {
		name := u
		users.Users[u] = &model.User{ID: u, Username: u, Name: &name, FederationStatus: model.FederationStatusOn}
	}
	svc.SetUserRepo(users)
	return svc, repo, pub, main
}

// requireStreamFile asserts that a stream body carries the attachment as a
// DriveFile next to its id.
func requireStreamFile(t *testing.T, body any, fileID string) {
	t.Helper()
	m, ok := body.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, fileID, m["fileId"])
	file, ok := m["file"].(entity.DriveFileEntity)
	require.True(t, ok, "the event carries file, not only fileId: %#v", m["file"])
	assert.Equal(t, fileID, file.ID)
	assert.Equal(t, "photo.png", file.Name)
}

// A direct message with an attachment is published with the file itself, on
// the chat stream and on the recipient's main stream, and returned with it:
// the client draws the media only from file (#4538).
func TestCreateMessageToUser_StreamCarriesTheFile(t *testing.T) {
	svc, _, pub, main := newFileSvc(t)
	msg, err := svc.CreateMessageToUser(context.Background(), "alice", "bob", "", "file_x")
	require.NoError(t, err)
	require.NotNil(t, msg.File, "the response of the send can carry the file too")
	assert.Equal(t, "file_x", msg.File.ID)

	require.Len(t, pub.userCalls, 1)
	requireStreamFile(t, pub.userCalls[0].body, "file_x")
	require.Len(t, main.calls, 1)
	assert.Equal(t, "newChatMessage", main.calls[0].eventType)
	requireStreamFile(t, main.calls[0].body, "file_x")
}

// The same for a room message.
func TestCreateMessageToRoom_StreamCarriesTheFile(t *testing.T) {
	svc, repo, pub, main := newFileSvc(t)
	seedRoom(t, repo, "r1", "alice", "bob")
	msg, err := svc.CreateMessageToRoom(context.Background(), "bob", "r1", "look", "file_x")
	require.NoError(t, err)
	require.NotNil(t, msg.File)

	require.Len(t, pub.roomCalls, 1)
	requireStreamFile(t, pub.roomCalls[0].body, "file_x")
	require.NotEmpty(t, main.calls)
	for _, c := range main.calls {
		requireStreamFile(t, c.body, "file_x")
	}
}

// A message without an attachment has no file, and an attachment that cannot
// be loaded leaves the send successful with only its id.
func TestCreateMessage_StreamWithoutAFile(t *testing.T) {
	svc, repo, pub, _ := newFileSvc(t)
	_, err := svc.CreateMessageToUser(context.Background(), "alice", "bob", "hi", "")
	require.NoError(t, err)
	body := pub.userCalls[0].body.(map[string]any)
	assert.NotContains(t, body, "file")
	assert.NotContains(t, body, "fileId")

	delete(repo.Files, "file_x")
	msg, err := svc.CreateMessageToUser(context.Background(), "alice", "bob", "", "file_x")
	require.NoError(t, err)
	assert.Nil(t, msg.File)
	body = pub.userCalls[1].body.(map[string]any)
	assert.Equal(t, "file_x", body["fileId"])
	assert.NotContains(t, body, "file")
}

// A failure to load the attachment does not fail the send: the event carries
// only the id.
func TestCreateMessage_AttachmentLoadFailureKeepsTheSend(t *testing.T) {
	svc, repo, pub, _ := newFileSvc(t)
	repo.FindMessageErr = errors.New("connection lost")
	msg, err := svc.CreateMessageToUser(context.Background(), "alice", "bob", "", "file_x")
	require.NoError(t, err)
	assert.Nil(t, msg.File)
	require.Len(t, pub.userCalls, 1)
	body := pub.userCalls[0].body.(map[string]any)
	assert.Equal(t, "file_x", body["fileId"])
	assert.NotContains(t, body, "file")
}

// An edited message keeps its attachment in the event.
func TestUpdateMessage_StreamCarriesTheFile(t *testing.T) {
	svc, _, pub, _ := newFileSvc(t)
	msg, err := svc.CreateMessageToUser(context.Background(), "alice", "bob", "before", "file_x")
	require.NoError(t, err)
	_, err = svc.UpdateMessage(context.Background(), "alice", msg.ID, new("after"))
	require.NoError(t, err)
	require.Len(t, pub.userCalls, 2)
	assert.Equal(t, corechat.EventEdited, pub.userCalls[1].eventType)
	requireStreamFile(t, pub.userCalls[1].body, "file_x")
}
