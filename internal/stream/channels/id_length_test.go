package channels

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/stream"
)

// TestInit_IDLength pins that the channels that keep an id without looking it
// up do not keep one that cannot exist.
func TestInit_IDLength(t *testing.T) {
	longest := strings.Repeat("a", 32)
	for _, tc := range []struct {
		name, param, topic string
		new                stream.ChannelFactory
		wantErr            error
		kept               func(stream.Channel) string
	}{
		{"channel", "channelId", "channel:", NewChannelTimeline, nil,
			func(c stream.Channel) string { return c.(*ChannelTimelineChannel).channelID }},
		{"reversiGame", "gameId", "reversiGame:", NewReversiGameFactory(nil).New, nil,
			func(c stream.Channel) string { return c.(*ReversiGameChannel).gameID }},
		{"chatUser", "otherId", "chatUserStream:alice-", NewChatUserFactory(nil).New, stream.ErrInvalidParams,
			func(c stream.Channel) string { return c.(*ChatUserChannel).otherID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newCtx(&model.User{ID: "alice"})
			ch := tc.new(ctx)
			assert.Equal(t, tc.wantErr, ch.Init(json.RawMessage(`{"`+tc.param+`":"`+longest+`a"}`)))
			assert.Empty(t, ctx.subs)
			assert.Empty(t, tc.kept(ch))

			ch = tc.new(ctx)
			require.NoError(t, ch.Init(json.RawMessage(`{"`+tc.param+`":"`+longest+`"}`)))
			assert.Equal(t, []string{tc.topic + longest}, ctx.subs)
		})
	}
}
