package stream

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/misc/hashtag"
	"github.com/elythia-network/elythia/internal/model"
)

// TestDispatcher_ConnectIDLength pins that a channel id over the limit is
// ignored without an answer, and one at the limit is accepted.
func TestDispatcher_ConnectIDLength(t *testing.T) {
	d, _, _, _, _ := newDispatcherWithFake(t)
	connect := func(id string) {
		body, _ := json.Marshal(map[string]any{"id": id, "channel": "test", "pong": true})
		d.HandleClientMessage("connect", body)
	}
	connect(strings.Repeat("a", maxChannelIDLen+1))
	assert.Empty(t, d.channels)
	connect(strings.Repeat("a", maxChannelIDLen))
	assert.Len(t, d.channels, 1)
}

// TestDispatcher_TopicLength pins that the longest topic something is
// published to can be subscribed, and a longer one leaves nothing behind.
func TestDispatcher_TopicLength(t *testing.T) {
	longest := "hashtag:" + strings.Repeat("\U0001F600", hashtag.MaxTagLength)
	bus := newStubBus()
	registry := NewRegistry()
	registry.Register("test", func(ctx ChannelContext) Channel { return &fakeChannel{ctx: ctx} })
	d := NewDispatcher(NewConnection("c1", &model.User{ID: "alice"}, newFakeConn()), registry, bus)
	d.HandleClientMessage("connect", json.RawMessage(`{"id":"abc","channel":"test"}`))

	d.subscribe("abc", longest+"a")
	assert.Equal(t, []string{"topic-a"}, bus.subscribed)
	assert.Len(t, d.topics, 1)
	assert.Len(t, d.channels["abc"].topics, 1)
	d.subscribe("abc", longest)
	assert.Equal(t, []string{"topic-a", longest}, bus.subscribed)
}
