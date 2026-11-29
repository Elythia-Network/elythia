package federation

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/safehttp"
)

// プロキシが複数あれば、先頭のプロキシへの接続で失敗した取得を次のプロキシで
// 送り直す (#4291)。巻き戻せる body (users/show の JSON) はそのまま届く。
func TestNewRemoteStatsFetcher_FailsOverAcrossProxies(t *testing.T) {
	var got string
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.URL.Host + " " + string(b)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(live.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	dead := l.Addr().String()
	require.NoError(t, l.Close())

	f := NewRemoteStatsFetcher(nil, "", nil, safehttp.WithProxies([]string{"http://" + dead, live.URL}, nil))
	resp, err := f.client.Post("http://93.184.215.14/api/users/show", "application/json", strings.NewReader(`{"username":"a"}`))
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, `93.184.215.14 {"username":"a"}`, got)
}
