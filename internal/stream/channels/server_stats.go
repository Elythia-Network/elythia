package channels

import (
	"encoding/json"

	"github.com/elythia-network/elythia/internal/stream"
)

// StatsLogProvider returns recent stats snapshots for `requestLog` responses.
// ServerStatsChannel / QueueStatsChannel が共通で使う narrow interface
// (stream.ServerStatsPublisher / QueueStatsPublisher が満たす)。
// 循環依存を避けるため interface で受け取る。
type StatsLogProvider interface {
	Log(maxLen int) []json.RawMessage
}

// ServerStatsChannel broadcasts server statistics.
type ServerStatsChannel struct {
	ctx       stream.ChannelContext
	logger    StatsLogProvider // optional: nil なら requestLog で空配列を返す
	roles     AdminRoleChecker
	connected bool
}

// NewServerStatsFactory returns a ChannelFactory for "serverStats". roles decides who
// may subscribe; logger serves requestLog and may be nil, in which case the
// answer is always an empty list.
func NewServerStatsFactory(logger StatsLogProvider, roles AdminRoleChecker) stream.ChannelFactory {
	return func(ctx stream.ChannelContext) stream.Channel {
		return &ServerStatsChannel{ctx: ctx, logger: logger, roles: roles}
	}
}

func (c *ServerStatsChannel) Init(_ json.RawMessage) error {
	// 本家 2026.12.1 から、見られるのはモデレーターだけ (requireModerator)
	if connectedModerator(c.ctx, c.roles) == nil {
		return stream.ErrInvalidParams
	}
	c.connected = true
	c.ctx.Subscribe("serverStats")
	return nil
}

func (c *ServerStatsChannel) OnRedisEvent(payload []byte) {
	_ = c.ctx.Send("stats", json.RawMessage(payload))
}

// OnClientMessage handles requestLog from the client. body は TS 互換の
// `{ id?: string, length?: int }` 形式。length が指定されていれば最大それまで、
// 未指定なら publisher 側 default (200) で返す。logger が wire されていない
// 場合は空配列を返す (移行期 / テスト用 fallback)。
func (c *ServerStatsChannel) OnClientMessage(msgType string, body json.RawMessage) {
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
	_ = json.Unmarshal(body, &req) // 失敗時は length=0 で publisher デフォルト
	_ = c.ctx.Send("statsLog", c.logger.Log(req.Length))
}

// ShouldShare implements stream.ShareableChannel.
func (c *ServerStatsChannel) ShouldShare() bool { return true }

// RequiredPermission implements stream.PermittedChannel.
func (c *ServerStatsChannel) RequiredPermission() string { return "read:admin:server-info" }

func (c *ServerStatsChannel) Dispose() {
	if c.connected {
		c.ctx.Unsubscribe("serverStats")
	}
}
