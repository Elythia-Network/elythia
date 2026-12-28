package chat_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// failingChatRepo makes every room / message lookup look like a database
// failure rather than a missing row.
type failingChatRepo struct {
	*testutil.MockChatRepository
	err error
}

func (r *failingChatRepo) FindRoomByID(string) (*model.ChatRoom, error)  { return nil, r.err }
func (r *failingChatRepo) FindRoomByURI(string) (*model.ChatRoom, error) { return nil, r.err }
func (r *failingChatRepo) FindMessageByID(string) (*model.ChatMessage, error) {
	return nil, r.err
}

// **DB 障害を ErrNotFound に丸めないこと** (#2792)。
//
// handler の `mapChatErr` は `ErrNotFound` を 400 にするので、service で潰すと
// 接続断が「そんなメッセージは無い」として返る。
//
// **gate は `internal/core` を walk しない**ので、ここが唯一の回帰検知。
func TestChatService_DBFailureIsNotNotFound(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	ctx := context.Background()

	newFailing := func() *corechat.Service {
		idGen, _ := id.NewGenerator("aidx")
		return corechat.NewService(&failingChatRepo{
			MockChatRepository: testutil.NewMockChatRepository(),
			err:                dbErr,
		}, idGen, nil, nil, nil)

	}

	for _, tt := range []struct {
		name string
		run  func(*corechat.Service) error
	}{
		{"UpdateMessage", func(s *corechat.Service) error {
			_, err := s.UpdateMessage(ctx, "u1", "m1", new("x"))
			return err
		}},
		{"DeleteMessage", func(s *corechat.Service) error {
			return s.DeleteMessage(ctx, "u1", "m1")
		}},
		{"MarkReadByMessageID", func(s *corechat.Service) error {
			return s.MarkReadByMessageID(ctx, "u1", "m1")
		}},
		{"CreateMessageToRoom", func(s *corechat.Service) error {
			_, err := s.CreateMessageToRoom(ctx, "u1", "r1", "hi", "")
			return err
		}},
		// #2994 で room lookup が入った 3 つ。**DB 障害を「その room は無い」に
		// 丸めると**、EnsureRoomViaAP は二重取り込みへ進んで UNIQUE index に当たり、
		// 残りは「知らない room」として ack されて招待や退出が黙って落ちる。
		{"EnsureRoomViaAP", func(s *corechat.Service) error {
			return s.EnsureRoomViaAP("https://remote.example/chat/rooms/r1", "G", "", "u1")
		}},
		{"RemoveInvitationViaAP", func(s *corechat.Service) error {
			return s.RemoveInvitationViaAP("https://remote.example/chat/rooms/r1", "u1")
		}},
		{"RemoveMemberViaAP", func(s *corechat.Service) error {
			return s.RemoveMemberViaAP("https://remote.example/chat/rooms/r1", "u1")
		}},
		{"CreateRoomMessageViaAP", func(s *corechat.Service) error {
			return s.CreateRoomMessageViaAP("https://remote.example/m/1",
				&model.User{ID: "u1"}, "https://remote.example/chat/rooms/r1", "hi", "", nil)
		}},
		{"React", func(s *corechat.Service) error {
			return s.React(ctx, "m1", &model.User{ID: "u1"}, "👍")
		}},
		{"Unreact", func(s *corechat.Service) error {
			return s.Unreact(ctx, "m1", &model.User{ID: "u1"}, "👍")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.run(newFailing())
			require.Error(t, err)
			assert.False(t, errors.Is(err, corechat.ErrNotFound),
				"DB 障害が not-found に丸められている")
			assert.False(t, errors.Is(err, corechat.ErrMessageAccess),
				"DB 障害がアクセスエラーに丸められている")
			assert.ErrorIs(t, err, dbErr, "元の error がそのまま返るべき")
		})
	}
}

// メンバーかどうかを引けないときは、その error を返す。ErrForbidden にすると、連合で
// 届いたルームのメッセージが再試行されずに捨てられる。
func TestChatService_MembershipLookupFailureIsNotForbidden(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	ctx := context.Background()
	roomURI := "https://remote.example/chat/rooms/r1"
	room := &model.ChatRoom{ID: "r1", OwnerID: "owner", URI: &roomURI}

	newService := func() (*corechat.Service, *testutil.MockChatRepository) {
		repo := testutil.NewMockChatRepository()
		repo.Rooms["r1"] = room
		roomID := "r1"
		repo.Messages["m1"] = &model.ChatMessage{ID: "m1", FromUserID: "owner", ToRoomID: &roomID}
		idGen, _ := id.NewGenerator("aidx")
		return corechat.NewService(repo, idGen, nil, nil, nil), repo
	}

	for _, tt := range []struct {
		name string
		run  func(*corechat.Service) error
	}{
		{"CreateRoomMessageViaAP", func(s *corechat.Service) error {
			return s.CreateRoomMessageViaAP("https://remote.example/m/1", &model.User{ID: "u1"}, roomURI, "hi", "", nil)
		}},
		{"CreateMessageToRoom", func(s *corechat.Service) error {
			_, err := s.CreateMessageToRoom(ctx, "u1", "r1", "hi", "")
			return err
		}},
		{"React", func(s *corechat.Service) error {
			return s.React(ctx, "m1", &model.User{ID: "u1"}, "👍")
		}},
		{"HasPermissionToViewRoomInfo", func(s *corechat.Service) error {
			_, err := s.HasPermissionToViewRoomInfo("u1", room)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, repo := newService()
			repo.FindMembershipErr = dbErr
			assert.ErrorIs(t, tt.run(svc), dbErr)
		})
	}

	t.Run("HasPermissionToViewRoomInfo/invitation", func(t *testing.T) {
		svc, repo := newService()
		repo.FindInvitationErr = dbErr
		_, err := svc.HasPermissionToViewRoomInfo("u1", room)
		assert.ErrorIs(t, err, dbErr)
	})
	t.Run("not a member stays forbidden", func(t *testing.T) {
		svc, _ := newService()
		err := svc.CreateRoomMessageViaAP("https://remote.example/m/1", &model.User{ID: "u1"}, roomURI, "hi", "", nil)
		assert.ErrorIs(t, err, corechat.ErrForbidden)
	})
}
