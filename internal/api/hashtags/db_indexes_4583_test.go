package hashtags_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/api/hashtags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// handlerPlan runs one request and returns the response body and the generic plan of
// the statement it ran, as a prepared statement reused by pgx would get. Seq
// Scan is discouraged so that the plan shows whether the index can be used.
func handlerPlan(t *testing.T, run func(h *hashtags.Handler) string) (body, plan string) {
	t.Helper()
	var sql string
	var vars []any
	const hook = "test:record_4583"
	require.NoError(t, testDB.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
		sql, vars = tx.Statement.SQL.String(), append([]any(nil), tx.Statement.Vars...)
	}))
	defer func() { require.NoError(t, testDB.Callback().Query().Remove(hook)) }()
	body = run(hashtags.NewHandler(testDB, nil, nil, nil, nil))
	require.Contains(t, sql, `"hashtag"`)

	var lines []string
	require.NoError(t, testDB.Connection(func(conn *gorm.DB) error {
		defer conn.Exec(`DEALLOCATE gp_4583`) // PREPARE前に落ちたときのエラーは無視する
		tx := conn.Begin()
		require.NoError(t, tx.Error)
		defer tx.Rollback()
		for _, s := range []string{
			`SET LOCAL plan_cache_mode = force_generic_plan`,
			`SET LOCAL enable_seqscan = off`,
			`PREPARE gp_4583 AS ` + sql,
		} {
			require.NoError(t, tx.Exec(s).Error, s)
		}
		execute := `EXPLAIN EXECUTE gp_4583`
		if len(vars) > 0 {
			execute += `(` + strings.TrimSuffix(strings.Repeat("?, ", len(vars)), ", ") + `)`
		}
		return tx.Raw(execute, vars...).Scan(&lines).Error
	}))
	return body, strings.Join(lines, "\n")
}

// The hashtag picker and the explore page run these queries, and they must not
// read every hashtag (#4583).
func TestHashtagQueries_UseIndexes(t *testing.T) {
	cleanup()
	defer cleanup()
	require.NoError(t, testDB.Exec(`INSERT INTO "hashtag"
			("id", "name", "mentionedLocalUsersCount", "attachedLocalUsersCount", "attachedRemoteUsersCount")
		SELECT 'hi' || i, 'tag' || i, i, CASE WHEN i % 100 = 0 THEN i ELSE 0 END, CASE WHEN i % 100 = 1 THEN i ELSE 0 END
		FROM generate_series(1, 20000) i`).Error)
	// 前方一致の端。「_」は1文字の代わりではなく、そのままの文字として扱う。
	require.NoError(t, testDB.Exec(`INSERT INTO "hashtag" ("id", "name", "mentionedLocalUsersCount")
		VALUES ('hx1', 'a_b', 4), ('hx2', 'a_bc', 3), ('hx3', 'a1b', 2), ('hx4', 'a_c', 1), ('hx5', 'a_', 1)`).Error)
	require.NoError(t, testDB.Exec(`ANALYZE "hashtag"`).Error)

	for _, tc := range []struct {
		name, body, index, cond, want string
		list                          bool
	}{
		{"search", `{"query":"A_b"}`, "IDX_hashtag_name_prefix", `Index Cond: .*name.*~>=~.*name.*~<~`, `["a_b","a_bc"]`, false},
		{"local list", `{"sort":"+attachedLocalUsers","attachedToLocalUserOnly":true,"limit":1}`,
			"IDX_0c44bf4f680964145f2a68a341", `Index Scan Backward using`, `"tag":"tag20000"`, true},
		{"remote list", `{"sort":"+attachedRemoteUsers","attachedToRemoteUserOnly":true,"limit":1}`,
			"IDX_0b03cbcd7e6a7ce068efa8ecc2", `Index Scan Backward using`, `"tag":"tag19901"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, plan := handlerPlan(t, func(h *hashtags.Handler) string {
				endpoint := h.Search
				if tc.list {
					endpoint = h.List
				}
				rec := doPost(endpoint, tc.body)
				require.Equal(t, http.StatusOK, rec.Code)
				return rec.Body.String()
			})
			assert.Contains(t, body, tc.want)
			assert.Contains(t, plan, tc.index, plan)
			assert.Regexp(t, tc.cond, plan)
			assert.NotContains(t, plan, "Seq Scan", plan)
		})
	}
}
