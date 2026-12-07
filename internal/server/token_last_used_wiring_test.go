package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 組み立てた Server で app access token を使うと、止めるときまでに
// access_token.lastUsedAt が書かれる (#3065)。
func TestServer_RecordsAccessTokenLastUsed(t *testing.T) {
	t.Setenv(config.EnvOnlyServer, "1")
	t.Setenv(config.EnvOnlyQueue, "")
	if serverIntegrationDB == nil {
		t.Skip("PostgreSQL unavailable")
	}
	db := serverIntegrationDB

	mr := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, redisClient.Close()) })
	redisClients := &cache.RedisClients{
		Default: redisClient, Pubsub: redisClient, JobQueue: redisClient,
		Timelines: redisClient, Reactions: redisClient,
	}
	redisPort, err := strconv.Atoi(mr.Port())
	require.NoError(t, err)
	redisOptions := config.RedisOptions{Host: mr.Host(), Port: redisPort}
	cfg := &config.Config{
		URL: "http://example.test", Host: "example.test", Hostname: "example.test",
		Scheme: "http", WsScheme: "ws", ID: "aidx", TestMode: true,
		Redis: redisOptions, RedisForPubsub: redisOptions, RedisForJobQueue: redisOptions,
		RedisForTimelines: redisOptions, RedisForReactions: redisOptions,
	}

	userID, tokenID, token := "lastused-user", "lastused-token", "lastused-app-token"
	cleanup := func() {
		require.NoError(t, db.Where("id = ?", tokenID).Delete(&model.AccessToken{}).Error)
		require.NoError(t, db.Where("id = ?", userID).Delete(&model.User{}).Error)
	}
	cleanup()
	t.Cleanup(cleanup)
	require.NoError(t, repository.NewUserRepository(db).Create(&model.User{ID: userID, Username: "lastused_user", UsernameLower: "lastused_user"}))
	issued := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, repository.NewAccessTokenRepository(db).Create(&model.AccessToken{
		ID: tokenID, Token: token, Hash: "hash-" + tokenID, UserID: userID,
		Permission: model.StringArray{"read:account"}, LastUsedAt: &issued,
	}))

	srv, err := New(cfg, db, redisClients)
	require.NoError(t, err)
	before := time.Now().Add(-time.Second)
	req := httptest.NewRequest(http.MethodPost, "/api/i", bytes.NewReader([]byte(`{}`)))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, srv.Shutdown(context.Background()))

	got, err := repository.NewAccessTokenRepository(db).FindByID(tokenID)
	require.NoError(t, err)
	require.NotNil(t, got.LastUsedAt)
	assert.True(t, got.LastUsedAt.After(before), "lastUsedAt stayed at %v", *got.LastUsedAt)
}
