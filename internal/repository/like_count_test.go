package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// 親の削除 (親の行からCASCADEでいいねの行へ) と重なっても、逆の順でロックを
// 取り合ってデッドロックにならない。
func TestDeleteLike_WaitsForParentBeforeTheLikeRow(t *testing.T) {
	user := insertTestUser(t, "u_lkc_1", "lkcuser1")
	defer cleanupUser(t, user.ID)
	p := newTestPage("lkc_page_1", user.ID, "locked")
	require.NoError(t, NewPageRepository(testDB).Create(p))
	defer cleanupPage(t, p.ID)
	repo := NewPageLikeRepository(testDB)
	like := &model.PageLike{ID: "lkc_l1", UserID: user.ID, PageID: p.ID}
	require.NoError(t, repo.Create(like))

	tx := testDB.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	require.NoError(t, tx.Exec(`SELECT 1 FROM "page" WHERE id = ? FOR UPDATE`, p.ID).Error)

	type result struct {
		n   int64
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := repo.Delete(like)
		done <- result{n, err}
	}()
	// 取り消しがロック待ちに入るのを待つ。早すぎても、検出できないだけで落ちはしない。
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, tx.Exec(`DELETE FROM "page" WHERE id = ?`, p.ID).Error)
	require.NoError(t, tx.Commit().Error)

	got := <-done
	require.NoError(t, got.err)
	assert.Zero(t, got.n)
}
