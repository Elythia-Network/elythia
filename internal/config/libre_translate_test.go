package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// libreTranslate.allowedPrivateNetworks は翻訳だけに効き、全体の
// allowedPrivateNetworks を広げない。読めない値は起動を止める (#4505)。
func TestLoad_LibreTranslateAllowedPrivateNetworks(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, testYAML+"\nlibreTranslate:\n  allowedPrivateNetworks:\n    - 127.0.0.1/32\n    - 10.0.0.0/8\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"127.0.0.1/32", "10.0.0.0/8"}, cfg.LibreTranslateAllowedPrivateNetworks)
	assert.Empty(t, cfg.AllowedPrivateNetworks)

	cfg, err = Load(writeTestConfig(t, testYAML))
	require.NoError(t, err)
	assert.Empty(t, cfg.LibreTranslateAllowedPrivateNetworks)

	for _, bad := range []string{"127.0.0.1", "localhost", "10.0.0.0/33", "''"} {
		_, err := Load(writeTestConfig(t, testYAML+"\nlibreTranslate:\n  allowedPrivateNetworks:\n    - "+bad+"\n"))
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "libreTranslate.allowedPrivateNetworks", bad)
	}
}
