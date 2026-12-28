package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/elythia-network/elythia/internal/core/cache"
)

// reactionsRedisPingTimeout bounds the check of the reactions Redis at startup.
const reactionsRedisPingTimeout = 3 * time.Second

// warnUnreachableReactionsRedis logs an error and returns true when
// `redisForReactions` points at another Redis than `redis` and that Redis does
// not answer.
//
// 起動時に繋がることを確かめるのは既定の Redis だけ。#4578 より前の版は
// redisForReactions を読まなかったので、誤った値を書いたまま動いていることが
// ある。バッファへ書けないと、リアクションのたびに接続を待ってから DB へ書く
// (#4621) ので、ここで知らせる。バッファは無効のこともあるので、起動は止めない。
func warnUnreachableReactionsRedis(clients *cache.RedisClients) bool {
	if cache.SameRedis(clients.Default, clients.Reactions) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), reactionsRedisPingTimeout)
	defer cancel()
	if err := clients.Reactions.Ping(ctx).Err(); err != nil {
		slog.Error("redisForReactions does not answer; while enableReactionsBuffering is on, each reaction waits for it and then writes the count to the DB",
			"address", clients.Reactions.Options().Addr, "error", err)
		return true
	}
	return false
}
