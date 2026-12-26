package testutil

import (
	"context"
	"net"
	"sync/atomic"

	"github.com/redis/go-redis/v9"
)

// RedisRoundTrips counts how often a client talks to Redis: one per command
// sent alone and one per pipeline.
type RedisRoundTrips struct {
	n         atomic.Int64
	scanCount atomic.Int64
}

// ScanCount returns the COUNT of the last SCAN the client sent alone. miniredis
// は COUNT を見ないので、往復の数では確かめられない。
func (c *RedisRoundTrips) ScanCount() int64 { return c.scanCount.Load() }

// CountRedisRoundTrips starts counting the round trips of rdb.
func CountRedisRoundTrips(rdb redis.UniversalClient) *RedisRoundTrips {
	c := &RedisRoundTrips{}
	rdb.AddHook(c)
	return c
}

// During returns how many round trips fn makes.
func (c *RedisRoundTrips) During(fn func()) int64 {
	before := c.n.Load()
	fn()
	return c.n.Load() - before
}

// count skips the commands that prepare a new connection.
func (c *RedisRoundTrips) count(first redis.Cmder) {
	switch first.Name() {
	case "hello", "client", "auth", "select":
	default:
		c.n.Add(1)
	}
}

// DialHook implements redis.Hook.
func (c *RedisRoundTrips) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

// ProcessHook implements redis.Hook.
func (c *RedisRoundTrips) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		c.count(cmd)
		if args := cmd.Args(); cmd.Name() == "scan" && len(args) > 0 {
			if n, ok := args[len(args)-1].(int64); ok {
				c.scanCount.Store(n)
			}
		}
		return next(ctx, cmd)
	}
}

// ProcessPipelineHook implements redis.Hook.
func (c *RedisRoundTrips) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if len(cmds) > 0 {
			c.count(cmds[0])
		}
		return next(ctx, cmds)
	}
}
