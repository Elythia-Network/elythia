package backup

import (
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
)

// 用途ごとの Redis を分けた構成で、後始末がそれぞれの接続先を見る。
func TestRedisCleanupTargets_UsesTheClientOfEachPurpose(t *testing.T) {
	client := func(addr string) *redis.Client {
		c := redis.NewClient(&redis.Options{Addr: addr})
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	clients := &cache.RedisClients{Default: client("d:1"), Pubsub: client("p:1"), JobQueue: client("j:1"), Timelines: client("t:1"), Reactions: client("r:1")}
	got := redisCleanupTargets(&config.Config{}, clients)
	assert.Same(t, clients.Default, got.Default.Client)
	assert.Same(t, clients.Timelines, got.Timelines.Client)
	assert.Same(t, clients.Reactions, got.Reactions.Client)
	assert.Same(t, clients.JobQueue, got.JobQueue.Client)
}
