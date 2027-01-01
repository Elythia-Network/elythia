package chat

import (
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// userHistoryRepo returns rows as the history.
type userHistoryRepo struct {
	*testutil.MockChatRepository
	rows []*model.ChatMessage
}

func (r userHistoryRepo) ListUserHistory(string, int, string) ([]*model.ChatMessage, error) {
	return r.rows, nil
}

// Messages must not be returned without the reactions whose users could not be
// read, nor be marked as read then (#4676).
func TestChat_ReactionUserReadFailureIs500(t *testing.T) {
	h, repo, files := attachedHandler(t)
	working := testutil.NewMockUserRepository()
	working.Users[u1.ID], working.Users[u2.ID] = u1, u2
	text, room, fileID := "hello", "r1", "f1"
	files.Files[fileID] = &model.DriveFile{ID: fileID, UserID: &u1.ID}
	repo.Rooms[room] = &model.ChatRoom{ID: room, OwnerID: u1.ID}
	require.NoError(t, repo.CreateMessage(&model.ChatMessage{ID: "m1", FromUserID: u2.ID, FromUser: u2, ToUserID: &u1.ID, Text: &text, FileID: &fileID, Reactions: model.StringArray{u1.ID + "/👍"}}))
	require.NoError(t, repo.CreateMessage(&model.ChatMessage{ID: "m2", FromUserID: u2.ID, FromUser: u2, ToRoomID: &room, Text: &text, Reactions: model.StringArray{u1.ID + "/👍"}}))

	h.repo = userHistoryRepo{repo, []*model.ChatMessage{repo.Messages["m1"]}}

	for _, tt := range []struct {
		name, body, read string
		handler          func(*echo.Context) error
	}{
		{"messages/show", `{"messageId":"m1"}`, "", h.MessagesShow},
		{"messages by user", `{"userId":"` + u2.ID + `"}`, "", h.Messages},
		{"messages by room", `{"roomId":"r1"}`, "", h.Messages},
		{"messages/search", `{"query":"hello"}`, "", h.MessagesSearch},
		{"user-timeline", `{"userId":"` + u2.ID + `"}`, "user:" + u1.ID + ":" + u2.ID, h.UserTimeline},
		{"room-timeline", `{"roomId":"r1"}`, "room:" + u1.ID + ":r1", h.RoomTimeline},
		{"attached-chat-messages", `{"fileId":"f1"}`, "", h.AttachedChatMessages},
		{"history", `{}`, "", h.History},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo.ReadAllCalls = nil
			h.SetUserRepo(failingManyUsers{MockUserRepository: working})
			rec := post(tt.handler, tt.body, u1)
			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			assert.Empty(t, repo.ReadAllCalls)

			h.SetUserRepo(working)
			rec = post(tt.handler, tt.body, u1)
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "👍")
			if tt.read != "" {
				assert.Equal(t, []string{tt.read}, repo.ReadAllCalls)
			}
		})
	}
}
