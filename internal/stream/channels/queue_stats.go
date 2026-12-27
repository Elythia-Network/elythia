package channels

import (
	"encoding/json"

	"github.com/elythia-network/elythia/internal/stream"
)

// QueueStatsChannel broadcasts job queue statistics.
type QueueStatsChannel struct {
	ctx       stream.ChannelContext
	logger    StatsLogProvider // optional: nil なら requestLog で空配列を返す
	roles     AdminRoleChecker
	connected bool
}

// NewQueueStatsFactory returns a ChannelFactory for "queueStats". roles decides who
// may subscribe; logger serves requestLog and may be nil, in which case the
// answer is always an empty list.
func NewQueueStatsFactory(logger StatsLogProvider, roles AdminRoleChecker) stream.ChannelFactory {
	return func(ctx stream.ChannelContext) stream.Channel {
		return &QueueStatsChannel{ctx: ctx, logger: logger, roles: roles}
	}
}

func (c *QueueStatsChannel) Init(_ json.RawMessage) error {
	// 本家 2026.12.1 から、見られるのはモデレーターだけ (requireModerator)
	if connectedModerator(c.ctx, c.roles) == nil {
		return stream.ErrInvalidParams
	}
	c.connected = true
	c.ctx.Subscribe("queueStats")
	return nil
}

func (c *QueueStatsChannel) OnRedisEvent(payload []byte) {
	_ = c.ctx.Send("stats", json.RawMessage(payload))
}

// OnClientMessage handles requestLog from the client. server_stats と同形式。
func (c *QueueStatsChannel) OnClientMessage(msgType string, body json.RawMessage) {
	if msgType != "requestLog" {
		return
	}
	if c.logger == nil {
		_ = c.ctx.Send("statsLog", []any{})
		return
	}
	var req struct {
		Length int `json:"length"`
	}
	_ = json.Unmarshal(body, &req)
	_ = c.ctx.Send("statsLog", c.logger.Log(req.Length))
}

// ShouldShare implements stream.ShareableChannel.
func (c *QueueStatsChannel) ShouldShare() bool { return true }

// RequiredPermission implements stream.PermittedChannel.
func (c *QueueStatsChannel) RequiredPermission() string { return "read:admin:queue" }

func (c *QueueStatsChannel) Dispose() {
	if c.connected {
		c.ctx.Unsubscribe("queueStats")
	}
}
