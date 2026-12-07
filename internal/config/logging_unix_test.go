//go:build unix

package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 設定ファイルは 1 回だけ読む。パイプ (プロセス置換) では 2 回目が空になり、
// domains だけが黙って消える。
func TestLoad_ReadsTheFileOnce(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "config.yml")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	go func() {
		f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = f.WriteString(testYAML + "logging:\n  domains:\n    queue: debug\n")
	}()
	type result struct {
		cfg *Config
		err error
	}
	done := make(chan result, 1)
	// 2 回目に開くと書き手が居ないので止まる。止まったら落とす。
	go func() {
		cfg, err := Load(fifo)
		done <- result{cfg, err}
	}()
	select {
	case r := <-done:
		require.NoError(t, r.err)
		assert.Equal(t, map[string]any{"queue": "debug"}, r.cfg.Logging.Domains)
	case <-time.After(10 * time.Second):
		t.Fatal("Load opened the config file twice")
	}
}
