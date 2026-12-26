package chat

import (
	"errors"
	"net/http"
	"testing"

	"github.com/labstack/echo/v5"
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

func (r *failingChatRepo) FindRoomByID(string) (*model.ChatRoom, error) { return nil, r.err }
func (r *failingChatRepo) FindMessageByID(string) (*model.ChatMessage, error) {
	return nil, r.err
}

// **DB 障害を「そんな部屋 / メッセージは無い」にしない** (#2792)。
//
// chat は部屋の存在で権限を判定するので、障害を 400 で返すと「部屋が消えた」と
// 読めてしまう。監視でも 5xx が立たない。
func TestChat_DBFailureIsNot4xx(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	me := &model.User{ID: "u1"}

	// **本番と同じ配線にする。** `router.go` は `SetService` を無条件に呼ぶので、
	// service を張らないと `h.svc == nil` の legacy 枝だけを検証してしまう
	// (実際、messages/update と delete はその枝しか見ておらず、本番は 400 の
	// ままだった)。
	newFailing := func() *Handler {
		repo := &failingChatRepo{MockChatRepository: testutil.NewMockChatRepository(), err: dbErr}
		idGen, _ := id.NewGenerator("aidx")
		h := NewHandler(repo, idGen, nil, nil, nil)
		h.SetService(corechat.NewService(repo, idGen, nil, nil, nil))
		return h
	}

	for _, tt := range []struct {
		name string
		run  func(*Handler) int
	}{
		{"chat/rooms/update", func(h *Handler) int {
			return post(h.RoomsUpdate, `{"roomId":"r1","name":"x"}`, me).Code
		}},
		{"chat/rooms/delete", func(h *Handler) int {
			return post(h.RoomsDelete, `{"roomId":"r1"}`, me).Code
		}},
		{"chat/rooms/transfer-ownership", func(h *Handler) int {
			return post(h.RoomsTransferOwnership, `{"roomId":"r1","userId":"u2"}`, me).Code
		}},
		{"chat/messages/update", func(h *Handler) int {
			return post(h.MessagesUpdate, `{"messageId":"m1","text":"x"}`, me).Code
		}},
		{"chat/messages/delete", func(h *Handler) int {
			return post(h.MessagesDelete, `{"messageId":"m1"}`, me).Code
		}},
		{"chat/rooms/invitations/create", func(h *Handler) int {
			return post(h.InvitationsCreate, `{"roomId":"r1","userId":"u2"}`, me).Code
		}},
		{"chat/rooms/members/update-membership", func(h *Handler) int {
			return post(h.MembersUpdateMembership, `{"roomId":"r1","userId":"u2","isMuted":true}`, me).Code
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, http.StatusInternalServerError, tt.run(newFailing()),
				"DB 障害が 4xx に化けている (#2792)")
		})
	}
}

// **メンバーかどうかを引けないときに、「メンバーでない」として答えない** (#2792)。
// 部屋はあり、本人はメンバーなので、400 は「部屋が消えた」と読めてしまう。
func TestChat_MembershipLookupFailureIsNot4xx(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	me := &model.User{ID: "u1"}

	for _, tt := range []struct {
		name string
		body string
		run  func(*Handler) func(*echo.Context) error
	}{
		{"chat/rooms/show", `{"roomId":"r1"}`, func(h *Handler) func(*echo.Context) error { return h.RoomsShow }},
		{"chat/rooms/members", `{"roomId":"r1"}`, func(h *Handler) func(*echo.Context) error { return h.RoomsMembers }},
		{"chat/messages", `{"roomId":"r1"}`, func(h *Handler) func(*echo.Context) error { return h.Messages }},
		{"chat/messages/search", `{"roomId":"r1","query":"x"}`, func(h *Handler) func(*echo.Context) error { return h.MessagesSearch }},
		{"chat/messages/room-timeline", `{"roomId":"r1"}`, func(h *Handler) func(*echo.Context) error { return h.RoomTimeline }},
		{"chat/messages/create-to-room", `{"toRoomId":"r1","text":"x"}`, func(h *Handler) func(*echo.Context) error { return h.MessagesCreateToRoom }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandlerWithService()
			repo.Rooms["r1"] = &model.ChatRoom{ID: "r1", OwnerID: "u2", Owner: u2}
			seedMember(t, repo, "u1", "r1")
			require.Less(t, post(tt.run(h), tt.body, me).Code, 300, "障害が無ければ通る")

			repo.FindMembershipErr = dbErr
			assert.Equal(t, http.StatusInternalServerError, post(tt.run(h), tt.body, me).Code)
		})
	}
}
