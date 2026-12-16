package entitycompat

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/testutil"
)

var errRollbackBenchSQL = errors.New("rollback")

// tests/bench/ab/remote_followers.sql (--endpoints mixed、#4455) は、ベンチを流すまで
// 実際の DB で動かない。user / instance / following に既定値の無い NOT NULL の列が
// 足されると、ベンチの回で初めて落ちるので、ここで今の schema に流して確かめる。
// 行はトランザクションごと捨てる。
func TestBenchRemoteFollowersSQL(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)

	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "tests", "bench", "ab", "remote_followers.sql"))
	require.NoError(t, err)
	// psql の変数 (:followers) を、run.sh と同じく値に置き換える
	sql := strings.ReplaceAll(string(raw), ":followers", "3")
	var stmts []string
	for _, s := range strings.Split(regexp.MustCompile(`(?m)^--.*$`).ReplaceAllString(sql, ""), ";") {
		if s = strings.TrimSpace(s); s != "" {
			stmts = append(stmts, s)
		}
	}
	require.Len(t, stmts, 5, "the script's statements (update, instance, users, follows, count)")

	err = db.Transaction(func(tx *gorm.DB) error {
		// seed の利用者 2 人と、フォローさせない別のローカルの利用者
		for _, name := range []string{"benchadmin", "benchuser1", "instance.actor"} {
			require.NoError(t, tx.Exec(`INSERT INTO "user" (id, username, "usernameLower") VALUES (?, ?, ?)`,
				"0000000000"+strings.ToLower(name[len(name)-6:]), name, strings.ToLower(name)).Error)
		}
		for _, s := range stmts[:4] {
			require.NoError(t, tx.Exec(s).Error, s)
		}
		var follows int64
		require.NoError(t, tx.Raw(stmts[4]).Scan(&follows).Error)
		assert.Equal(t, int64(3*2), follows, "3 remote followers for each of the 2 seed users")

		// 受け口の inbox は利用者ごとに分かれている (同じだと 1 つのノートの配送がまとまる)
		var inboxes int64
		require.NoError(t, tx.Raw(`SELECT count(DISTINCT "followerSharedInbox") FROM following WHERE "followerHost" = 'blackhole'`).Scan(&inboxes).Error)
		assert.Equal(t, int64(3), inboxes)
		return errRollbackBenchSQL
	})
	require.ErrorIs(t, err, errRollbackBenchSQL)
}
