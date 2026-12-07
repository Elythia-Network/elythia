package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/config"
	"github.com/elythia-network/elythia/internal/core/cache"
)

// admin/self-check は、設定を読んだときに見つけた効いていない設定を出す (#3056)。
func TestNewSelfCheckRunner_PassesConfigWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte("url: http://remote.example\nport: 3000\nid: aidx\n"), 0o600))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	require.NotEmpty(t, cfg.Warnings())

	s := &Server{config: cfg, redis: &cache.RedisClients{}}
	runner := s.newSelfCheckRunner(nil, nil)
	require.NotNil(t, runner.deps.ConfigWarnings)
	assert.Equal(t, cfg.Warnings(), runner.deps.ConfigWarnings())
}
