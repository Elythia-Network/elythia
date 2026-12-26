package cache

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/redis/go-redis/v9"
)

// RedisClients holds multiple Redis connections for different purposes.
type RedisClients struct {
	Default   *redis.Client
	Pubsub    *redis.Client
	JobQueue  *redis.Client
	Timelines *redis.Client
	Reactions *redis.Client
}

// NewRedisClients creates Redis clients from configuration.
func NewRedisClients(cfg *config.Config) (*RedisClients, error) {
	clients := &RedisClients{
		Default:   newRedisClient(cfg.Redis),
		Pubsub:    newRedisClient(cfg.RedisForPubsub),
		JobQueue:  newRedisClient(cfg.RedisForJobQueue),
		Timelines: newRedisClient(cfg.RedisForTimelines),
		Reactions: newRedisClient(cfg.RedisForReactions),
	}

	ctx := context.Background()
	if err := clients.Default.Ping(ctx).Err(); err != nil {
		// 作った client を閉じる。閉じないと、繋がるまで試し直す呼び出し元
		// (バックアップ用のサービス) で、試すたびに接続の pool が残る。
		_ = clients.Close()
		return nil, fmt.Errorf("failed to connect to Redis: %w", err)
	}

	if sock := unixSocketPath(cfg.Redis); sock != "" {
		slog.Info("connected to Redis", "socket", sock)
	} else {
		slog.Info("connected to Redis",
			"host", cfg.Redis.Host,
			"port", cfg.Redis.Port,
		)
	}

	return clients, nil
}

// SameRedis reports whether a and b use the same database of the same address.
func SameRedis(a, b *redis.Client) bool {
	x, y := a.Options(), b.Options()
	return x.Network == y.Network && x.Addr == y.Addr && x.DB == y.DB
}

// newRedisClient creates one client. Tests replace it to see the clients.
var newRedisClient = NewClient

// NewClient creates a client for one Redis configuration, over TCP or a UNIX
// domain socket. It does not connect.
func NewClient(opts config.RedisOptions) *redis.Client {
	return redis.NewClient(buildRedisOptions(opts))
}

// unixSocketPath は config から UNIX domain socket パスを取り出す。
// `redis.path` (ioredis 流) を最優先し、未指定時は `redis.host` が socket
// パス ("/" 始まり) のときに限ってそれを採用する。それ以外は "" を返す
// (= TCP 接続にフォールバック)。
func unixSocketPath(opts config.RedisOptions) string {
	if opts.Path != "" {
		return opts.Path
	}
	if config.IsUnixSocketPath(opts.Host) {
		return opts.Host
	}
	return ""
}

// buildRedisOptions maps mk-go の config.RedisOptions を go-redis の
// redis.Options に変換する。`redis.path` (ioredis 互換 alias) もしくは
// Host が UNIX domain socket パス ("/" 始まり) のときは Network を "unix"
// に切り替え、Addr にはパスをそのまま入れる。そうでなければ従来どおり
// host:port 形式の TCP 接続にする (#519)。
func buildRedisOptions(opts config.RedisOptions) *redis.Options {
	// go-redisのデフォルトPoolSizeはruntime.GOMAXPROCS * 10。
	// 明示的に指定された場合のみ上書きする（0はgo-redisデフォルトを意味する）。
	poolSize := 0
	if opts.PoolSize != nil {
		poolSize = *opts.PoolSize
	}

	if sock := unixSocketPath(opts); sock != "" {
		return &redis.Options{
			Network:  "unix",
			Addr:     sock,
			Password: opts.Pass,
			DB:       opts.DB,
			Username: opts.Username,
			PoolSize: poolSize,
		}
	}
	return &redis.Options{
		Addr:     fmt.Sprintf("%s:%d", opts.Host, opts.Port),
		Password: opts.Pass,
		DB:       opts.DB,
		Username: opts.Username,
		PoolSize: poolSize,
	}
}

// Close closes all Redis connections.
func (r *RedisClients) Close() error {
	for _, c := range []*redis.Client{
		r.Default, r.Pubsub, r.JobQueue, r.Timelines, r.Reactions,
	} {
		if err := c.Close(); err != nil {
			return err
		}
	}
	return nil
}

// KeyPrefix returns the key prefix for Redis keys.
func KeyPrefix(cfg *config.Config) string {
	return cfg.Redis.Prefix + ":"
}
