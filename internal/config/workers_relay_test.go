package config

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const relayYAML = "workersRelay:\n  endpoint: https://relay.example.workers.dev\n  secrets:\n    - secretone\n"

// proxies に workers を書くと、その位置に中継 Worker が入る (#4304)。
// OutboundProxies は workers を除き、OutboundRoutes は並びのまま返す。
func TestLoad_WorkersRelay(t *testing.T) {
	cfg, err := Load(writeTestConfig(t, testYAML+"\nproxies:\n  - http://a.example:3128\n  - workers\n  - http://b.example:3128\n"+relayYAML))
	require.NoError(t, err)
	assert.Equal(t, []string{"http://a.example:3128", "http://b.example:3128"}, cfg.OutboundProxies())
	assert.Equal(t, []string{"http://a.example:3128", "workers", "http://b.example:3128"}, cfg.OutboundRoutes())
	assert.True(t, cfg.UsesWorkersRelay())
	assert.Equal(t, WorkersRelayOptions{
		Endpoint:   "https://relay.example.workers.dev",
		Secrets:    []string{"secretone"},
		Purposes:   []string{"deliver"},
		DailyLimit: DefaultWorkersRelayDailyLimit,
	}, cfg.WorkersRelay)

	cfg, err = Load(writeTestConfig(t, testYAML+"\nproxies:\n  - http://a.example:3128\n  - workers\n"+
		"workersRelay:\n  endpoint: https://relay.example\n  secrets: [secretone, secrettwo]\n  purposes: [deliver, fetch]\n  dailyLimit: 1000\n  viaProxy: true\n"))
	require.NoError(t, err)
	assert.Equal(t, WorkersRelayOptions{
		Endpoint:   "https://relay.example",
		Secrets:    []string{"secretone", "secrettwo"},
		Purposes:   []string{"deliver", "fetch"},
		DailyLimit: 1000,
		ViaProxy:   true,
	}, cfg.WorkersRelay)

	// preferFor は purposes の一部を選ぶ (#4413)。
	cfg, err = Load(writeTestConfig(t, testYAML+"\nproxies:\n  - http://a.example:3128\n  - workers\n"+relayYAML+
		"  purposes: [deliver, fetch]\n  preferFor: [deliver]\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"deliver", "fetch"}, cfg.WorkersRelay.Purposes)
	assert.Equal(t, []string{"deliver"}, cfg.WorkersRelay.PreferFor)

	// 重複は 1 つにまとめ、最初に出た順を保つ。
	cfg, err = Load(writeTestConfig(t, testYAML+"\nproxies:\n  - http://a.example:3128\n  - workers\n"+relayYAML+
		"  purposes: [fetch, deliver, fetch]\n  preferFor: [deliver, deliver]\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"fetch", "deliver"}, cfg.WorkersRelay.Purposes)
	assert.Equal(t, []string{"deliver"}, cfg.WorkersRelay.PreferFor)
}

func TestLoad_WorkersRelayValidation(t *testing.T) {
	const proxies = "proxies:\n  - http://a.example:3128\n  - workers\n"
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{name: "listed twice", yaml: "proxies:\n  - workers\n  - http://a.example:3128\n  - workers\n" + relayYAML, wantErr: `"workers" is listed 2 times`},
		{name: "no proxy", yaml: "proxies:\n  - workers\n" + relayYAML, wantErr: "list at least one forward proxy"},
		{name: "no endpoint", yaml: proxies + "workersRelay:\n  secrets: [secretone]\n", wantErr: "invalid workersRelay.endpoint"},
		{name: "http endpoint", yaml: proxies + "workersRelay:\n  endpoint: http://relay.example\n  secrets: [secretone]\n", wantErr: "invalid workersRelay.endpoint"},
		{name: "endpoint with credentials", yaml: proxies + "workersRelay:\n  endpoint: https://user:secretpass@relay.example\n  secrets: [secretone]\n", wantErr: "invalid workersRelay.endpoint"},
		{name: "endpoint with path", yaml: proxies + "workersRelay:\n  endpoint: https://relay.example/elythia\n  secrets: [secretone]\n", wantErr: "invalid workersRelay.endpoint"},
		{name: "endpoint with query", yaml: proxies + "workersRelay:\n  endpoint: https://relay.example/?a=b\n  secrets: [secretone]\n", wantErr: "invalid workersRelay.endpoint"},
		{name: "endpoint with fragment", yaml: proxies + "workersRelay:\n  endpoint: https://relay.example/#a\n  secrets: [secretone]\n", wantErr: "invalid workersRelay.endpoint"},
		{name: "no secret", yaml: proxies + "workersRelay:\n  endpoint: https://relay.example\n", wantErr: "invalid workersRelay.secrets"},
		{name: "three secrets", yaml: proxies + "workersRelay:\n  endpoint: https://relay.example\n  secrets: [secretone, secrettwo, secretthree]\n", wantErr: "invalid workersRelay.secrets"},
		{name: "empty secret", yaml: proxies + "workersRelay:\n  endpoint: https://relay.example\n  secrets: [secretone, '']\n", wantErr: "invalid workersRelay.secrets[1]"},
		{name: "unknown purpose", yaml: proxies + relayYAML + "  purposes: [deliver, inbox]\n", wantErr: "invalid workersRelay.purposes[1]"},
		{name: "media purpose", yaml: proxies + relayYAML + "  purposes: [media]\n", wantErr: "invalid workersRelay.purposes[0]"},
		{name: "other purpose", yaml: proxies + relayYAML + "  purposes: [fetch, other]\n", wantErr: "invalid workersRelay.purposes[1]"},
		{name: "preferFor outside purposes", yaml: proxies + relayYAML + "  purposes: [deliver]\n  preferFor: [deliver, fetch]\n", wantErr: `invalid workersRelay.preferFor[1]: "fetch" is not in workersRelay.purposes`},
		{name: "preferFor outside the default purposes", yaml: proxies + relayYAML + "  preferFor: [fetch]\n", wantErr: "invalid workersRelay.preferFor[0]: \"fetch\" is not in workersRelay.purposes (default: deliver)"},
		{name: "preferFor media", yaml: proxies + relayYAML + "  preferFor: [media]\n", wantErr: "invalid workersRelay.preferFor[0]"},
		{name: "zero limit", yaml: proxies + relayYAML + "  dailyLimit: 0\n", wantErr: "invalid workersRelay.dailyLimit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeTestConfig(t, testYAML+"\n"+tt.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			for _, secret := range []string{"secretone", "secrettwo", "secretpass"} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}

// proxies に workers が無ければ workersRelay は使わず、起動時に 1 行警告する。
// 使わない設定は検査しない。
func TestLoad_WorkersRelayUnused(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))

	cfg, err := Load(writeTestConfig(t, testYAML+"\nproxies:\n  - http://a.example:3128\nworkersRelay:\n  endpoint: http://relay.example\n"))
	require.NoError(t, err)
	assert.False(t, cfg.UsesWorkersRelay())
	assert.Equal(t, WorkersRelayOptions{}, cfg.WorkersRelay)
	assert.Contains(t, buf.String(), "the relay worker is not used")

	buf.Reset()
	_, err = Load(writeTestConfig(t, testYAML))
	require.NoError(t, err)
	assert.NotContains(t, buf.String(), "workersRelay")
}

func TestLoad_WorkersRelayFromEnv(t *testing.T) {
	t.Setenv("MK_WORKERSRELAY_ENDPOINT", "https://env.example")
	t.Setenv("MK_WORKERSRELAY_DAILYLIMIT", "5")
	t.Setenv("MK_WORKERSRELAY_VIAPROXY", "true")
	cfg, err := Load(writeTestConfig(t, testYAML+"\nproxies:\n  - http://a.example:3128\n  - workers\n"+relayYAML))
	require.NoError(t, err)
	assert.Equal(t, "https://env.example", cfg.WorkersRelay.Endpoint)
	assert.Equal(t, int64(5), cfg.WorkersRelay.DailyLimit)
	assert.True(t, cfg.WorkersRelay.ViaProxy)
}

// preferFor は purposes と同じく、設定ファイルにキーがあるときだけ MK_ で
// 上書きできる (#4413)。
func TestLoad_WorkersRelayPreferForFromEnv(t *testing.T) {
	const base = "\nproxies:\n  - http://a.example:3128\n  - workers\n" + relayYAML + "  purposes: [deliver, fetch]\n"
	t.Setenv("MK_WORKERSRELAY_PREFERFOR", "deliver,fetch")
	cfg, err := Load(writeTestConfig(t, testYAML+base+"  preferFor: [deliver]\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"deliver", "fetch"}, cfg.WorkersRelay.PreferFor)

	cfg, err = Load(writeTestConfig(t, testYAML+base))
	require.NoError(t, err)
	assert.Empty(t, cfg.WorkersRelay.PreferFor, "キーが無ければ MK_ は読まない")
}

func TestConfig_OutboundRoutesOnLiteral(t *testing.T) {
	assert.Nil(t, (&Config{}).OutboundRoutes())
	assert.Equal(t, []string{"http://a.example"}, (&Config{Proxy: "http://a.example"}).OutboundRoutes())
	assert.False(t, (&Config{Proxy: "http://a.example"}).UsesWorkersRelay())
}

// purposes を書いていないときだけ、preferFor のエラーに既定値を添える。
func TestLoad_WorkersRelayPreferForErrorHint(t *testing.T) {
	const proxies = "\nproxies:\n  - http://a.example:3128\n  - workers\n"
	_, err := Load(writeTestConfig(t, testYAML+proxies+relayYAML+"  purposes: [deliver]\n  preferFor: [fetch]\n"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "default", "書いた purposes と比べたときは既定値を添えない")

	_, err = Load(writeTestConfig(t, testYAML+proxies+relayYAML+"  preferFor: [fetch]\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "(default: deliver)")
}
