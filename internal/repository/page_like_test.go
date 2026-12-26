package repository

import (
	"context"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPageLikeRepository_LifeCycle(t *testing.T) {
	pageRepo := NewPageRepository(testDB)
	repo := NewPageLikeRepository(testDB)
	user := insertTestUser(t, "u_plr_1", "pluser1")
	defer cleanupUser(t, user.ID)

	p := newTestPage("pg_pl_1", user.ID, "alpha")
	require.NoError(t, pageRepo.Create(p))
	defer cleanupPage(t, p.ID)

	pl := &model.PageLike{ID: "pl_pair_1", UserID: user.ID, PageID: p.ID}
	require.NoError(t, repo.Create(pl))
	defer testDB.Exec(`DELETE FROM "page_like" WHERE id = ?`, pl.ID)

	got, err := repo.FindByPair(user.ID, p.ID)
	require.NoError(t, err)
	assert.Equal(t, pl.ID, got.ID)

	exists, err := repo.Exists(user.ID, p.ID)
	require.NoError(t, err)
	assert.True(t, exists)

	n, err := repo.Delete(pl)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	// 先に消されていたら0件。
	n, err = repo.Delete(pl)
	require.NoError(t, err)
	assert.Zero(t, n)
	_, err = repo.FindByPair(user.ID, p.ID)
	assert.Error(t, err)
}

func TestPageLikeRepository_FindByPair_NotFound(t *testing.T) {
	repo := NewPageLikeRepository(testDB)
	_, err := repo.FindByPair("nope", "nope")
	assert.Error(t, err)
}

func TestPageLikeRepository_Exists_False(t *testing.T) {
	repo := NewPageLikeRepository(testDB)
	exists, err := repo.Exists("nope", "nope")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestPageLikeRepository_Exists_QueryError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	db := testDB.WithContext(ctx)
	repo := NewPageLikeRepository(db)
	_, err := repo.Exists("any", "any")
	assert.Error(t, err)
}

// #1773: ListLikedPageIDs は userID が like した pageID の部分集合を返す。
func TestPageLikeRepository_ListLikedPageIDs(t *testing.T) {
	pageRepo := NewPageRepository(testDB)
	repo := NewPageLikeRepository(testDB)
	user := insertTestUser(t, "u_pllp_1", "pllpuser1")
	defer cleanupUser(t, user.ID)

	p1 := newTestPage("pg_llp_1", user.ID, "alpha")
	p2 := newTestPage("pg_llp_2", user.ID, "beta")
	require.NoError(t, pageRepo.Create(p1))
	require.NoError(t, pageRepo.Create(p2))
	defer cleanupPage(t, p1.ID)
	defer cleanupPage(t, p2.ID)

	pl := &model.PageLike{ID: "pl_llp_1", UserID: user.ID, PageID: p1.ID}
	require.NoError(t, repo.Create(pl))
	defer testDB.Exec(`DELETE FROM "page_like" WHERE id = ?`, pl.ID)

	ids, err := repo.ListLikedPageIDs(user.ID, []string{p1.ID, p2.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{p1.ID}, ids)

	// empty pageIDs は query せず nil を返す。
	ids, err = repo.ListLikedPageIDs(user.ID, nil)
	require.NoError(t, err)
	assert.Nil(t, ids)
}

func TestPageLikeRepository_ListLikedPageIDs_QueryError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	db := testDB.WithContext(ctx)
	repo := NewPageLikeRepository(db)
	_, err := repo.ListLikedPageIDs("any", []string{"p1"})
	assert.Error(t, err)
}

// 行と数は1つのトランザクションで変わる。片方だけが残ることは無い。
func TestPageLikeRepository_KeepsLikedCount(t *testing.T) {
	pageRepo := NewPageRepository(testDB)
	repo := NewPageLikeRepository(testDB)
	user := insertTestUser(t, "u_plc_1", "plcuser1")
	defer cleanupUser(t, user.ID)
	p := newTestPage("pl_cnt_1", user.ID, "count")
	require.NoError(t, pageRepo.Create(p))
	defer cleanupPage(t, p.ID)

	likes := func() (rows int64, count int) {
		require.NoError(t, testDB.Model(&model.PageLike{}).Where(`"pageId" = ?`, p.ID).Count(&rows).Error)
		got, err := pageRepo.FindByID(p.ID)
		require.NoError(t, err)
		return rows, got.LikedCount
	}
	setCount := func(n int) {
		require.NoError(t, testDB.Model(&model.Page{}).Where("id = ?", p.ID).UpdateColumn("likedCount", n).Error)
	}
	like := func(id string) *model.PageLike {
		return &model.PageLike{ID: id, UserID: user.ID, PageID: p.ID}
	}

	require.NoError(t, repo.Create(like("plc_l1")))
	rows, count := likes()
	assert.EqualValues(t, 1, rows)
	assert.Equal(t, 1, count)

	// 既にいいね済みなら、数も増やさない。
	assert.True(t, IsUniqueViolation(repo.Create(like("plc_l2"))))
	_, count = likes()
	assert.Equal(t, 1, count)

	// 数がずれて0になっていた行でも、負にはしない。
	setCount(0)
	n, err := repo.Delete(like("plc_l1"))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	rows, count = likes()
	assert.Zero(t, rows)
	assert.Zero(t, count)

	// 行が無ければ数を減らさない。
	setCount(2)
	n, err = repo.Delete(like("plc_l1"))
	require.NoError(t, err)
	assert.Zero(t, n)
	_, count = likes()
	assert.Equal(t, 2, count)

	// 数を書けなければ (integerの上限)、いいねの行も残さない。
	setCount(math.MaxInt32)
	require.Error(t, repo.Create(like("plc_l3")))
	rows, _ = likes()
	assert.Zero(t, rows)

	missing := like("plc_l4")
	missing.PageID = "gone"
	assert.ErrorIs(t, repo.Create(missing), ErrNotFound)
}

// いいねと取り消しが重なっても、数は残った行の数と一致する。
func TestPageLikeRepository_ConcurrentLikeAndUnlike(t *testing.T) {
	pageRepo := NewPageRepository(testDB)
	repo := NewPageLikeRepository(testDB)
	user := insertTestUser(t, "u_plc_2", "plcuser2")
	defer cleanupUser(t, user.ID)
	p := newTestPage("pl_cnt_2", user.ID, "race")
	require.NoError(t, pageRepo.Create(p))
	defer cleanupPage(t, p.ID)

	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := range 25 {
				if err := repo.Create(&model.PageLike{ID: fmt.Sprintf("plr_%d_%d", w, i), UserID: user.ID, PageID: p.ID}); err != nil {
					assert.True(t, IsUniqueViolation(err), "%v", err)
				}
				if l, err := repo.FindByPair(user.ID, p.ID); err == nil {
					_, err := repo.Delete(l)
					assert.NoError(t, err)
				}
			}
		})
	}
	wg.Wait()
	var rows int64
	require.NoError(t, testDB.Model(&model.PageLike{}).Where(`"pageId" = ?`, p.ID).Count(&rows).Error)
	got, err := pageRepo.FindByID(p.ID)
	require.NoError(t, err)
	assert.EqualValues(t, rows, got.LikedCount)
}
