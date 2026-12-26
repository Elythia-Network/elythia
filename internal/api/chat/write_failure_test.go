package chat

import (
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

// failingWriteRepo reads normally and fails every update and delete the chat
// handlers issue.
type failingWriteRepo struct {
	*testutil.MockChatRepository
}

func (failingWriteRepo) DeleteRoom(string) error                          { return errMock }
func (failingWriteRepo) DeleteMembership(string, string) error            { return errMock }
func (failingWriteRepo) UpdateMembership(*model.ChatRoomMembership) error { return errMock }
func (failingWriteRepo) UpdateMessage(*model.ChatMessage) error           { return errMock }
func (failingWriteRepo) DeleteMessage(string) error                       { return errMock }
func (failingWriteRepo) MarkRead(string, string) error                    { return errMock }
func (failingWriteRepo) DeleteInvitation(string) error                    { return errMock }
func (failingWriteRepo) UpdateInvitation(*model.ChatRoomInvitation) error { return errMock }

// 書き込みに失敗したのに 204 を返さない。service を張った形 (本番) と張らない形の
// 両方で見る。
func TestChat_WriteFailureIs500(t *testing.T) {
	type handlerFunc = func(*echo.Context) error
	for _, tt := range []struct {
		name string
		user *model.User
		body string
		run  func(*Handler) handlerFunc
	}{
		{"rooms/delete", u2, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.RoomsDelete }},
		{"rooms/leave", u1, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.RoomsLeave }},
		{"rooms/mute", u1, `{"roomId":"r1","mute":true}`, func(h *Handler) handlerFunc { return h.RoomsMute }},
		{"rooms/unmute", u1, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.RoomsUnmute }},
		{"rooms/members/ban", u2, `{"roomId":"r1","userId":"u1"}`, func(h *Handler) handlerFunc { return h.MembersBan }},
		{"rooms/members/update-membership", u2, `{"roomId":"r1","userId":"u1","isMuted":true}`, func(h *Handler) handlerFunc { return h.MembersUpdateMembership }},
		{"rooms/join", u1, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.RoomsJoin }},
		{"rooms/join by the owner", u2, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.RoomsJoin }},
		{"rooms/invitations/accept", u1, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.InvitationsAccept }},
		{"rooms/invitations/accept by the owner", u2, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.InvitationsAccept }},
		{"rooms/invitations/reject", u1, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.InvitationsReject }},
		{"rooms/invitations/ignore", u1, `{"roomId":"r1"}`, func(h *Handler) handlerFunc { return h.InvitationsIgnore }},
		{"rooms/invitations/delete", u2, `{"invitationId":"inv1"}`, func(h *Handler) handlerFunc { return h.InvitationsDelete }},
		{"messages/update", u1, `{"messageId":"m1","text":"new"}`, func(h *Handler) handlerFunc { return h.MessagesUpdate }},
		{"messages/delete", u1, `{"messageId":"m1"}`, func(h *Handler) handlerFunc { return h.MessagesDelete }},
		{"messages/read", u1, `{"messageId":"m1"}`, func(h *Handler) handlerFunc { return h.MessagesRead }},
	} {
		for _, withService := range []bool{true, false} {
			name := tt.name + "/legacy"
			if withService {
				name = tt.name + "/service"
			}
			t.Run(name, func(t *testing.T) {
				repo := testutil.NewMockChatRepository()
				repo.Rooms["r1"] = &model.ChatRoom{ID: "r1", OwnerID: "u2"}
				seedMember(t, repo, "u1", "r1")
				repo.Invitations["inv1"] = &model.ChatRoomInvitation{ID: "inv1", UserID: "u1", RoomID: "r1"}
				repo.Invitations["inv2"] = &model.ChatRoomInvitation{ID: "inv2", UserID: "u2", RoomID: "r1"}
				to := "u2"
				repo.Messages["m1"] = &model.ChatMessage{ID: "m1", FromUserID: "u1", ToUserID: &to}

				idGen, _ := id.NewGenerator("aidx")
				h := NewHandler(failingWriteRepo{repo}, idGen, nil, nil, nil)
				if withService {
					h.SetService(corechat.NewService(failingWriteRepo{repo}, idGen, nil, nil, nil))
				}
				assert.Equal(t, http.StatusInternalServerError, post(tt.run(h), tt.body, tt.user).Code)
			})
		}
	}
}

// 消せなかった部屋を「消した」とモデレーションログに残さない。
func TestRoomsDelete_FailureIsNotLogged(t *testing.T) {
	repo := testutil.NewMockChatRepository()
	repo.Rooms["r1"] = &model.ChatRoom{ID: "r1", OwnerID: "u2"}
	idGen, _ := id.NewGenerator("aidx")
	h := NewHandler(failingWriteRepo{repo}, idGen, nil, nil, nil)
	h.SetModeratorChecker(fakeModeratorChecker{mods: map[string]bool{"u1": true}})
	log := &stubModLog{}
	h.SetModLog(log)
	require.Equal(t, http.StatusInternalServerError, post(h.RoomsDelete, `{"roomId":"r1"}`, u1).Code)
	assert.Empty(t, log.types)
}

// 対象の行を引けないときも、「何もすることが無い」として 204 を返さない。
func TestChat_LookupFailureBeforeWriteIs500(t *testing.T) {
	h, repo := newTestHandlerWithService()
	repo.FindMembershipErr = errMock
	repo.FindInvitationErr = errMock
	assert.Equal(t, http.StatusInternalServerError, post(h.RoomsLeave, `{"roomId":"r1"}`, u1).Code)
	assert.Equal(t, http.StatusInternalServerError, post(h.RoomsUnmute, `{"roomId":"r1"}`, u1).Code)
	assert.Equal(t, http.StatusInternalServerError, post(h.InvitationsIgnore, `{"roomId":"r1"}`, u1).Code)
}

// メンバーでない・招待が無いときの応答は変えない。
func TestChat_NothingToWriteIs204(t *testing.T) {
	h, _ := newTestHandlerWithService()
	assert.Equal(t, http.StatusNoContent, post(h.RoomsLeave, `{"roomId":"r1"}`, u1).Code)
	assert.Equal(t, http.StatusNoContent, post(h.RoomsUnmute, `{"roomId":"r1"}`, u1).Code)
	assert.Equal(t, http.StatusNoContent, post(h.InvitationsIgnore, `{"roomId":"r1"}`, u1).Code)
}

// メンバーになれなかった承諾で招待を消すと、入り直せない。招待を残して 500 を返し、
// やり直せば参加できる。
func TestInvitationsAccept_KeepsTheInvitationWhenJoiningFails(t *testing.T) {
	h, repo := newTestHandlerWithService()
	repo.Rooms["r1"] = &model.ChatRoom{ID: "r1", OwnerID: "u2"}
	repo.Invitations["inv1"] = &model.ChatRoomInvitation{ID: "inv1", UserID: "u1", RoomID: "r1"}

	repo.CreateErr = errMock
	assert.Equal(t, http.StatusInternalServerError, post(h.InvitationsAccept, `{"roomId":"r1"}`, u1).Code)
	assert.Contains(t, repo.Invitations, "inv1")
	assert.Empty(t, repo.Memberships)

	repo.CreateErr = nil
	require.Equal(t, http.StatusNoContent, post(h.InvitationsAccept, `{"roomId":"r1"}`, u1).Code)
	assert.Empty(t, repo.Invitations)
	assert.Len(t, repo.Memberships, 1)
}
