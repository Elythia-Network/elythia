package config

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// proxies の各要素に proxy と同じ検証をかける (#4291)。空の要素も起動を止める。
// エラーには何番目かを出し、値そのもの (認証情報を含みうる) は出さない。
func TestLoad_ProxiesValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{name: "two proxies", yaml: "proxies:\n  - http://a.example:3128\n  - socks5h://user:secretpass@b.example:1080\n"},
		{name: "empty list", yaml: "proxies: []\n"},
		{name: "second is a typo", yaml: "proxies:\n  - http://a.example:3128\n  - http//user:secretpass@b.example:3128\n", wantErr: "invalid proxies[1]"},
		{name: "unsupported scheme", yaml: "proxies:\n  - socks4://user:secretpass@a.example:1080\n", wantErr: "invalid proxies[0]: unsupported scheme"},
		{name: "empty entry", yaml: "proxies:\n  - http://a.example:3128\n  - ''\n", wantErr: "invalid proxies[1]: empty entry"},
		{name: "blank entry", yaml: "proxies:\n  - ' '\n", wantErr: "invalid proxies[0]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeTestConfig(t, testYAML+"\n"+tt.yaml))
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.NotContains(t, err.Error(), "secretpass", "エラーに認証情報を出した")
		})
	}
}

// 外向きに使うのは、proxies があればそれ、無ければ proxy だけ。両方あれば
// proxies を使い、起動時に 1 行警告する (値は出さない)。
func TestLoad_OutboundProxies(t *testing.T) {
	tests := []struct {
		name     string
		yaml     string
		want     []string
		wantWarn bool
	}{
		{name: "neither", yaml: ""},
		{name: "proxy only", yaml: "proxy: http://a.example:3128\n", want: []string{"http://a.example:3128"}},
		{name: "empty proxies falls back to proxy", yaml: "proxy: http://a.example:3128\nproxies: []\n", want: []string{"http://a.example:3128"}},
		{name: "proxies only", yaml: "proxies:\n  - http://a.example:3128\n  - http://b.example:3128\n", want: []string{"http://a.example:3128", "http://b.example:3128"}},
		{
			name:     "both",
			yaml:     "proxy: http://secretold.example:3128\nproxies:\n  - http://b.example:3128\n  - http://c.example:3128\n",
			want:     []string{"http://b.example:3128", "http://c.example:3128"},
			wantWarn: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// slog の default はプロセス共有なので、必ず元へ戻す (#2795)。
			prev := slog.Default()
			t.Cleanup(func() { slog.SetDefault(prev) })
			var buf bytes.Buffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))

			cfg, err := Load(writeTestConfig(t, testYAML+"\n"+tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.OutboundProxies())
			if tt.wantWarn {
				assert.Contains(t, buf.String(), "both proxies and proxy are set")
				assert.NotContains(t, buf.String(), "secretold", "警告に値を出した")
			} else {
				assert.NotContains(t, buf.String(), "proxies")
			}
		})
	}
}

// MK_PROXIES は proxyBypassHosts と同じく、設定ファイルにキーがあるときに
// カンマ区切りで上書きできる。上書きした値にも同じ検証がかかる。
func TestLoad_ProxiesFromEnv(t *testing.T) {
	base := testYAML + "\nproxies:\n  - http://file.example:3128\n"

	t.Setenv("MK_PROXIES", "http://a.example:3128,http://b.example:3128")
	cfg, err := Load(writeTestConfig(t, base))
	require.NoError(t, err)
	assert.Equal(t, []string{"http://a.example:3128", "http://b.example:3128"}, cfg.OutboundProxies())

	t.Setenv("MK_PROXIES", "http://a.example:3128,")
	_, err = Load(writeTestConfig(t, base))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid proxies[1]: empty entry")
}

func TestConfig_OutboundProxiesOnLiteral(t *testing.T) {
	assert.Nil(t, (&Config{}).OutboundProxies())
	assert.Equal(t, []string{"http://a.example"}, (&Config{Proxy: "http://a.example"}).OutboundProxies())
	assert.Equal(t, []string{"http://b.example"},
		(&Config{Proxy: "http://a.example", Proxies: []string{"http://b.example"}}).OutboundProxies())
}
