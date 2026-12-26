package chat

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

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
