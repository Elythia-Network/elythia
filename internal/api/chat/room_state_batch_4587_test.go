package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// roomStateRepo counts the membership / invitation reads.
type roomStateRepo struct {
	*testutil.MockChatRepository
	calls int
}

func (r *roomStateRepo) FindMembership(userID, roomID string) (*model.ChatRoomMembership, error) {
	r.calls++
	return r.MockChatRepository.FindMembership(userID, roomID)
}

func (r *roomStateRepo) FindInvitation(userID, roomID string) (*model.ChatRoomInvitation, error) {
	r.calls++
	return r.MockChatRepository.FindInvitation(userID, roomID)
}

func (r *roomStateRepo) ListMembershipsInRooms(userID string, ids []string) ([]*model.ChatRoomMembership, error) {
	r.calls++
	return r.MockChatRepository.ListMembershipsInRooms(userID, ids)
}

func (r *roomStateRepo) ListInvitedRoomIDs(userID string, ids []string) ([]string, error) {
	r.calls++
	return r.MockChatRepository.ListInvitedRoomIDs(userID, ids)
}

// ルームのメッセージの一覧は、閲覧者のミュートと招待を、メッセージの件数と
// ルームの数によらず1回ずつで引く (#4587)。
func TestPackMessagesDetailed_RoomStateLookupsDoNotGrow(t *testing.T) {
	setup := func(rooms, perRoom int) (*Handler, *roomStateRepo, []*model.ChatMessage) {
		h, mock := newTestHandler()
		repo := &roomStateRepo{MockChatRepository: mock}
		h.repo = repo
		var msgs []*model.ChatMessage
		for i := range perRoom {
			for j := range rooms {
				id := fmt.Sprintf("r%d", j)
				room := &model.ChatRoom{ID: id, Name: id, OwnerID: u2.ID, Owner: u2}
				if i == 0 && j%2 == 0 {
					require.NoError(t, mock.CreateMembership(&model.ChatRoomMembership{ID: "m" + id, UserID: u1.ID, RoomID: id, IsMuted: true}))
				} else if i == 0 {
					require.NoError(t, mock.CreateInvitation(&model.ChatRoomInvitation{ID: "i" + id, UserID: u1.ID, RoomID: id}))
				}
				msgs = append(msgs, &model.ChatMessage{ID: fmt.Sprintf("m%d-%d", i, j), FromUserID: u2.ID, FromUser: u2, ToRoomID: &id, ToRoom: room})
			}
		}
		return h, repo, msgs
	}
	check := func(h *Handler, msgs []*model.ChatMessage, meID string, want func(room string) (muted, invited bool)) {
		t.Helper()
		packed, err := h.packMessagesDetailed(msgs, meID)
		require.NoError(t, err)
		raw, err := json.Marshal(packed)
		require.NoError(t, err)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(raw, &rows))
		require.Len(t, rows, len(msgs))
		for i, row := range rows {
			require.Equal(t, msgs[i].ID, row["id"])
			room := row["toRoom"].(map[string]any)
			assert.Equal(t, room, row["room"])
			assert.Equal(t, *msgs[i].ToRoomID, room["id"])
			muted, invited := want(*msgs[i].ToRoomID)
			assert.Equal(t, muted, room["isMuted"], room["id"])
			assert.Equal(t, invited, room["invitationExists"], room["id"])
		}
	}
	byRoom := func(id string) (bool, bool) {
		even := id == "r0" || id == "r2" || id == "r4"
		return even, !even
	}
	neither := func(string) (bool, bool) { return false, false }

	for _, size := range [][2]int{{1, 2}, {1, 20}, {5, 3}} {
		h, repo, msgs := setup(size[0], size[1])
		check(h, msgs, u1.ID, byRoom)
		assert.Equal(t, 2, repo.calls, "ルーム%d件・各%d通", size[0], size[1])
	}

	// ルームの持ち主と、閲覧者の無い呼び出しでは引かない。
	h, repo, msgs := setup(2, 2)
	check(h, msgs, u2.ID, neither)
	check(h, msgs, "", neither)
	assert.Zero(t, repo.calls)

	// 引けなかったときは、メッセージは返して両方falseにする。
	repo.FindMembershipErr, repo.FindInvitationErr = errors.New("db down"), errors.New("db down")
	check(h, msgs, u1.ID, neither)
}

// 応答の経路でも、メッセージの件数によらない。
func TestRoomTimeline_RoomStateLookupsDoNotGrow(t *testing.T) {
	count := func(n int) int {
		h, mock := newTestHandler()
		repo := &roomStateRepo{MockChatRepository: mock}
		h.repo = repo
		id := "r1"
		room := &model.ChatRoom{ID: id, OwnerID: u2.ID, Owner: u2}
		mock.Rooms[id] = room
		seedMember(t, mock, u1.ID, id)
		for i := range n {
			m := fmt.Sprintf("m%02d", i)
			mock.Messages[m] = &model.ChatMessage{ID: m, FromUserID: u2.ID, FromUser: u2, ToRoomID: &id, ToRoom: room}
		}
		rec := post(h.RoomTimeline, `{"roomId":"r1","limit":50}`, u1)
		require.Equal(t, http.StatusOK, rec.Code)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
		require.Len(t, rows, n)
		return repo.calls
	}
	assert.Equal(t, count(1), count(20))
}
