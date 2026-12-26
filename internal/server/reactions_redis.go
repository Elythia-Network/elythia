package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/elythia-network/elythia/internal/core/cache"
	corereaction "github.com/elythia-network/elythia/internal/core/reaction"
)

// reactionsRedisPingTimeout bounds the check of the reactions Redis at startup.
const reactionsRedisPingTimeout = 3 * time.Second

// warnUnreachableReactionsRedis logs an error when `redisForReactions` points
// at another Redis than `redis` and that Redis does not answer.
//
// 起動時に繋がることを確かめるのは既定の Redis だけ。#4578 より前の版は
// redisForReactions を読まなかったので、誤った値を書いたまま動いていることが
// ある。バッファへ書けないとリアクションの数だけが黙って失われるので、ここで
// 知らせる。バッファは無効のこともあるので、起動は止めない。
func warnUnreachableReactionsRedis(clients *cache.RedisClients) {
	if corereaction.SameRedis(clients.Default, clients.Reactions) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), reactionsRedisPingTimeout)
	defer cancel()
	if err := clients.Reactions.Ping(ctx).Err(); err != nil {
		slog.Error("redisForReactions does not answer; reaction counts are lost while enableReactionsBuffering is on",
			"address", clients.Reactions.Options().Addr, "error", err)
	}
}
