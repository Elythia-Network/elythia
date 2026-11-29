package emojimeta

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/safehttp"
)

// プロキシが複数あれば、先頭のプロキシへの接続で失敗した取得を次のプロキシで
// 送り直す (#4291)。
func TestNewFetcher_FailsOverAcrossProxies(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "93.184.215.14", r.URL.Hostname(), "absolute-form で宛先を受ける")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"blob","category":"c","aliases":[],"license":null,"isSensitive":false}`))
	}))
	t.Cleanup(live.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	dead := l.Addr().String()
	require.NoError(t, l.Close())

	f := NewFetcher(nil, "", safehttp.WithProxies([]string{"http://" + dead, live.URL}, nil))
	m, err := f.fetchFrom(context.Background(), "http://93.184.215.14/api/emoji?name=blob", "blob")
	require.NoError(t, err)
	require.NotNil(t, m.Category)
	assert.Equal(t, "c", *m.Category)
}
