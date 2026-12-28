package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type deliveryStatus struct{ delivering, failed bool }

// deliveryStatusRepo records the delivery status of the messages.
type deliveryStatusRepo struct {
	*testutil.MockChatRepository
	statuses []deliveryStatus
}

func (r *deliveryStatusRepo) UpdateDeliveryStatus(_ string, delivering, failed bool) error {
	r.statuses = append(r.statuses, deliveryStatus{delivering, failed})
	return nil
}

// stubFiles answers the renderer's read of the attachment.
type stubFiles struct {
	files []*model.DriveFile
	err   error
}

func (s stubFiles) FindByIDs([]string) ([]*model.DriveFile, error) { return s.files, s.err }

// newAttachmentDelivery is a service of alice (local) with bob (remote), who is
// also a member of alice's room1.
func newAttachmentDelivery(t *testing.T, files stubFiles) (*corechat.Service, *deliveryStatusRepo, *fakeAPDeliverer) {
	t.Helper()
	repo := &deliveryStatusRepo{MockChatRepository: newFakeRepo()}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := corechat.NewService(repo, idGen, entity.NewPacker(nil, entity.PackerDeps{}), nil, nil)
	users := testutil.NewMockUserRepository()
	host, uri := "remote.example", "https://remote.example/users/bob"
	users.Users["alice"] = &model.User{ID: "alice", Username: "alice", FederationStatus: model.FederationStatusOn}
	users.Users["bob"] = &model.User{ID: "bob", Username: "bob", Host: &host, URI: &uri}
	urls := activitypub.NewURLBuilder("https://local.example")
	renderer := activitypub.NewRenderer(urls)
	renderer.SetFileResolver(files)
	deliverer := &fakeAPDeliverer{}
	svc.SetAPDelivery(users, renderer, urls, deliverer)
	seedRoom(t, repo.MockChatRepository, "room1", "alice", "bob")
	return svc, repo, deliverer
}

func TestCreateMessage_FederatesAFileOnlyMessage(t *testing.T) {
	file := &model.DriveFile{ID: "f1", Type: "image/png", URL: "https://local.example/files/a.png"}
	send := map[string]func(*corechat.Service) error{
		"direct": func(s *corechat.Service) error {
			_, err := s.CreateMessageToUser(context.Background(), "alice", "bob", "", "f1")
			return err
		},
		"room": func(s *corechat.Service) error {
			_, err := s.CreateMessageToRoom(context.Background(), "alice", "room1", "", "f1")
			return err
		},
	}
	for name, do := range send {
		t.Run(name, func(t *testing.T) {
			svc, _, deliverer := newAttachmentDelivery(t, stubFiles{files: []*model.DriveFile{file}})
			require.NoError(t, do(svc))
			require.Equal(t, 1, deliverer.called)
			var got struct {
				Object struct {
					Attachment []struct {
						URL string `json:"url"`
					} `json:"attachment"`
				} `json:"object"`
			}
			require.NoError(t, json.Unmarshal(deliverer.lastBody, &got))
			require.Len(t, got.Object.Attachment, 1)
			assert.Equal(t, file.URL, got.Object.Attachment[0].URL)
		})
		t.Run(name+" with an unreadable file", func(t *testing.T) {
			svc, repo, deliverer := newAttachmentDelivery(t, stubFiles{err: errors.New("db down")})
			require.NoError(t, do(svc), "the message itself is stored")
			assert.Zero(t, deliverer.called, "a message without its attachment is not sent")
			if name == "direct" {
				require.NotEmpty(t, repo.statuses)
				assert.Equal(t, deliveryStatus{failed: true}, repo.statuses[len(repo.statuses)-1])
			}
		})
	}
}

// receive are the two ways a message arrives over ActivityPub, from the remote
// user "rmt" to bob or to bob's room1.
var receive = map[string]func(*corechat.Service, string, corechat.RemoteAttachment) error{
	"direct": func(s *corechat.Service, uri string, a corechat.RemoteAttachment) error {
		_, err := s.CreateMessageViaAP(context.Background(), uri, &model.User{ID: "rmt", Username: "rmt"}, "bob", "", "", a)
		return err
	},
	"room": func(s *corechat.Service, uri string, a corechat.RemoteAttachment) error {
		return s.CreateRoomMessageViaAP(uri, &model.User{ID: "rmt", Username: "rmt"}, remoteRoomURI("room1"), "", "", a)
	},
}

func newAttachmentReceiver(t *testing.T) (*corechat.Service, *testutil.MockChatRepository, *capturePublisher, *stubMainPublisher) {
	t.Helper()
	svc, repo, pub, main := newFileSvc(t)
	require.NoError(t, repo.CreateRoom(remoteRoomRow("room1", "General", "bob")))
	require.NoError(t, repo.CreateMembership(&model.ChatRoomMembership{ID: "mem1", UserID: "rmt", RoomID: "room1"}))
	return svc, repo, pub, main
}

const inboundURI = "https://remote.example/chat/messages/m1"

func TestMessageViaAP_StoresAndStreamsTheAttachment(t *testing.T) {
	for name, do := range receive {
		t.Run(name, func(t *testing.T) {
			svc, repo, pub, main := newAttachmentReceiver(t)
			require.NoError(t, do(svc, inboundURI, func() (string, error) { return "file_x", nil }))

			stored, err := repo.FindMessageByURI(inboundURI)
			require.NoError(t, err)
			require.NotNil(t, stored.FileID)
			assert.Equal(t, "file_x", *stored.FileID)
			if name == "room" {
				require.Len(t, pub.roomCalls, 1)
				requireStreamFile(t, pub.roomCalls[0].body, "file_x")
			} else {
				require.Len(t, pub.userCalls, 1)
				requireStreamFile(t, pub.userCalls[0].body, "file_x")
			}
			require.Len(t, main.calls, 1)
			requireStreamFile(t, main.calls[0].body, "file_x")
		})
	}
}

func TestMessageViaAP_AttachmentFailureStoresNothing(t *testing.T) {
	for name, do := range receive {
		t.Run(name, func(t *testing.T) {
			svc, repo, _, _ := newAttachmentReceiver(t)
			dbErr := errors.New("db down")
			require.ErrorIs(t, do(svc, inboundURI, func() (string, error) { return "", dbErr }), dbErr)
			assert.Empty(t, repo.Messages, "the retry must not find a message without its attachment")
		})
	}
}

func TestMessageViaAP_UnusableAttachmentKeepsTheMessage(t *testing.T) {
	for name, do := range receive {
		t.Run(name, func(t *testing.T) {
			svc, repo, _, _ := newAttachmentReceiver(t)
			require.NoError(t, do(svc, inboundURI, func() (string, error) { return "", nil }))
			stored, err := repo.FindMessageByURI(inboundURI)
			require.NoError(t, err)
			assert.Nil(t, stored.FileID)
		})
	}
}

// The same activity arrives once per recipient, so another worker can store the
// message while this one fetches the attachment.
func TestMessageViaAP_StoredMeanwhileIsNotStoredTwice(t *testing.T) {
	for name, do := range receive {
		t.Run(name, func(t *testing.T) {
			svc, repo, pub, main := newAttachmentReceiver(t)
			require.NoError(t, do(svc, inboundURI, func() (string, error) {
				uri := inboundURI
				require.NoError(t, repo.CreateMessage(&model.ChatMessage{ID: "other", FromUserID: "rmt", URI: &uri}))
				return "file_x", nil
			}))
			assert.Len(t, repo.Messages, 1)
			assert.Empty(t, pub.userCalls)
			assert.Empty(t, pub.roomCalls)
			assert.Empty(t, main.calls)
		})
	}
}

func TestMessageViaAP_RefusedMessageDoesNotFetchTheAttachment(t *testing.T) {
	uri := inboundURI
	for name, tc := range map[string]struct {
		via     string
		prepare func(*corechat.Service, *testutil.MockChatRepository)
		wantErr error
	}{
		"direct already stored": {via: "direct", prepare: func(_ *corechat.Service, r *testutil.MockChatRepository) {
			r.Messages["m"] = &model.ChatMessage{ID: "m", URI: &uri}
		}},
		"room already stored": {via: "room", prepare: func(_ *corechat.Service, r *testutil.MockChatRepository) {
			r.Messages["m"] = &model.ChatMessage{ID: "m", URI: &uri}
		}},
		"role without chat": {via: "direct", wantErr: corechat.ErrRecipientChatUnavailable, prepare: func(s *corechat.Service, _ *testutil.MockChatRepository) {
			s.SetPolicyResolver(fixedPolicies{value: "unavailable"})
		}},
		"scope": {via: "direct", wantErr: corechat.ErrChatScopeViolation, prepare: func(s *corechat.Service, _ *testutil.MockChatRepository) {
			users := testutil.NewMockUserRepository()
			users.Users["bob"] = &model.User{ID: "bob", Username: "bob", ChatScope: "none"}
			s.SetUserRepo(users)
		}},
		"blocked": {via: "direct", wantErr: corechat.ErrChatBlocked, prepare: func(s *corechat.Service, _ *testutil.MockChatRepository) {
			blocks := testutil.NewMockBlockingRepository()
			require.NoError(t, blocks.Create(&model.Blocking{ID: "b1", BlockerID: "bob", BlockeeID: "rmt"}))
			s.SetBlockingRepoForTest(blocks)
		}},
		"not a room member": {via: "room", wantErr: corechat.ErrForbidden, prepare: func(_ *corechat.Service, r *testutil.MockChatRepository) {
			clear(r.Memberships)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			svc, repo, _, _ := newAttachmentReceiver(t)
			tc.prepare(svc, repo)
			called := false
			err := receive[tc.via](svc, inboundURI, func() (string, error) { called = true; return "file_x", nil })
			require.ErrorIs(t, err, tc.wantErr)
			assert.False(t, called)
		})
	}
}

// failingLookupRepo fails to look a message up by its URI after works times.
type failingLookupRepo struct {
	*testutil.MockChatRepository
	works, lookups int
}

func (r *failingLookupRepo) FindMessageByURI(uri string) (*model.ChatMessage, error) {
	if r.lookups++; r.lookups > r.works {
		return nil, assert.AnError
	}
	return r.MockChatRepository.FindMessageByURI(uri)
}

// Not knowing whether the message was stored meanwhile is not a reason to
// store it again.
func TestMessageViaAP_UnknownDuplicateIsReceivedAgain(t *testing.T) {
	for works, fetched := range []int{0, 1} {
		repo := &failingLookupRepo{MockChatRepository: testutil.NewMockChatRepository(), works: works}
		idGen, err := id.NewGenerator("aidx")
		require.NoError(t, err)
		svc := corechat.NewService(repo, idGen, nil, nil, nil)
		calls := 0
		_, err = svc.CreateMessageViaAP(context.Background(), inboundURI, &model.User{ID: "rmt"}, "bob", "", "",
			func() (string, error) { calls++; return "file_x", nil })
		require.ErrorIs(t, err, assert.AnError)
		assert.Equal(t, fetched, calls)
		assert.Empty(t, repo.Messages)
	}

	repo := &failingLookupRepo{MockChatRepository: testutil.NewMockChatRepository()}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := corechat.NewService(repo, idGen, nil, nil, nil)
	err = svc.CreateRoomMessageViaAP(inboundURI, &model.User{ID: "rmt"}, "https://example.com/rooms/r", "", "", nil)
	require.ErrorIs(t, err, assert.AnError)
}
