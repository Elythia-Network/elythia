package server

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/core/cache"
)

func TestWarnUnreachableReactionsRedis(t *testing.T) {
	client := func(addr string) *redis.Client {
		c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1})
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	down := miniredis.RunT(t)
	downAddr := down.Addr()
	down.Close()
	up := miniredis.RunT(t).Addr()
	for name, tc := range map[string]struct {
		def, reactions string
		want           bool
	}{
		"another Redis that is down": {up, downAddr, true},
		"another Redis that answers": {up, miniredis.RunT(t).Addr(), false},
		// 既定の Redis が落ちていることは、接続のときに確かめている。
		"the default Redis": {downAddr, downAddr, false},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			got := warnUnreachableReactionsRedis(&cache.RedisClients{Default: client(tc.def), Reactions: client(tc.reactions)})
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.want, bytes.Contains(logs.Bytes(), []byte("redisForReactions does not answer")), logs.String())
		})
	}
}
