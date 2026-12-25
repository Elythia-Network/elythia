package chat_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corechat "github.com/elythia-network/elythia/internal/core/chat"
	"github.com/elythia-network/elythia/internal/model"
)

// Sending a reaction the message already has from the same user succeeds
// without a second `react` event: the row does not change, and the client
// appends every event it receives, so the reaction was shown once per request
// until the next reload (#4537).
func TestReact_DMRepeatedReactionIsPublishedOnce(t *testing.T) {
	svc, repo, pub := newSvc(t)
	to := "bob"
	repo.Messages["m1"] = &model.ChatMessage{ID: "m1", FromUserID: "carol", ToUserID: &to}
	reactor := &model.User{ID: "bob", Username: "bob"}

	for range 3 {
		require.NoError(t, svc.React(context.Background(), "m1", reactor, "👍"))
	}
	require.Len(t, pub.userCalls, 1, "one event for one stored reaction")
	assert.Equal(t, corechat.EventReact, pub.userCalls[0].eventType)
	assert.Equal(t, []string{"bob/👍"}, []string(repo.Messages["m1"].Reactions))

	// 別の種類のリアクションは、同じ人でも足せて配信される (本家と同じ)。
	require.NoError(t, svc.React(context.Background(), "m1", reactor, "🎉"))
	require.Len(t, pub.userCalls, 2)
	assert.Equal(t, "🎉", pub.userCalls[1].body.(map[string]any)["reaction"])
}

// The same in a room, where another member's identical emoji is a different
// reaction and is published.
func TestReact_RoomRepeatedReactionIsPublishedOnce(t *testing.T) {
	svc, repo, pub := newSvc(t)
	room := "r1"
	seedRoom(t, repo, "r1", "alice", "bob")
	repo.Messages["m1"] = &model.ChatMessage{ID: "m1", FromUserID: "carol", ToRoomID: &room}

	require.NoError(t, svc.React(context.Background(), "m1", &model.User{ID: "alice"}, "👍"))
	require.NoError(t, svc.React(context.Background(), "m1", &model.User{ID: "alice"}, "👍"))
	require.Len(t, pub.roomCalls, 1)

	require.NoError(t, svc.React(context.Background(), "m1", &model.User{ID: "bob"}, "👍"))
	require.Len(t, pub.roomCalls, 2)
	assert.Empty(t, pub.userCalls)
}

// A reaction that was removed can be sent again, and is published again.
func TestReact_PublishedAgainAfterUnreact(t *testing.T) {
	svc, repo, pub := newSvc(t)
	to := "bob"
	repo.Messages["m1"] = &model.ChatMessage{ID: "m1", FromUserID: "carol", ToUserID: &to}
	reactor := &model.User{ID: "bob", Username: "bob"}

	require.NoError(t, svc.React(context.Background(), "m1", reactor, "👍"))
	require.NoError(t, svc.Unreact(context.Background(), "m1", reactor, "👍"))
	require.NoError(t, svc.React(context.Background(), "m1", reactor, "👍"))

	var types []string
	for _, c := range pub.userCalls {
		types = append(types, c.eventType)
	}
	assert.Equal(t, []string{corechat.EventReact, corechat.EventUnreact, corechat.EventReact}, types)
}
