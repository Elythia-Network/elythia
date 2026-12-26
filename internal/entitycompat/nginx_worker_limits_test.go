package entitycompat

import (
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// 同梱の nginx 設定が、worker 1 つ・既定の接続数で頭打ちにならないこと (#4588)。
//
// 中継する接続は 1 本で 2 つ (クライアントと mk-go の側) 数えるので、worker 1 つ・
// 1024 本では、開いたままの WebSocket が約 500 本で全体が止まる。
func TestBundledNginxWorkerLimits(t *testing.T) {
	t.Parallel()
	require.NotEmpty(t, bundledNginxConfigs)

	number := func(body, directive string) int {
		m := regexp.MustCompile(`(?m)^\s*` + directive + `\s+(\d+)\s*;`).FindStringSubmatch(body)
		require.NotNilf(t, m, "%s が無い", directive)
		n, err := strconv.Atoi(m[1])
		require.NoError(t, err)
		return n
	}
	for _, path := range bundledNginxConfigs {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		body := stripNginxComments(string(raw))

		require.Regexp(t, `(?m)^worker_processes\s+auto\s*;`, body, "%s: worker が 1 つになる", path)
		events, ok := nginxBlockBody(body, "events {")
		require.True(t, ok, "%s: events が無い", path)
		connections := number(events, "worker_connections")
		require.GreaterOrEqual(t, connections, 4096, path)
		// 足りないと、接続の上限より先に「開けるファイルの数」で受け付けが止まる
		require.Greater(t, number(body, "worker_rlimit_nofile"), connections*2, path)
	}
}
