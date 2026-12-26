package clips

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreclip "github.com/elythia-network/elythia/internal/core/clip"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingClipReads counts the reads the clip lists make.
type countingClipReads struct{ clips, notes, favorites, users int }

type countingClipRepo struct {
	*testutil.MockClipRepository
	n   *countingClipReads
	err error
}

func (r countingClipRepo) FindByID(id string) (*model.Clip, error) {
	r.n.clips++
	return r.MockClipRepository.FindByID(id)
}

// FindByIDs returns the rows in reverse, as SQL promises no order.
func (r countingClipRepo) FindByIDs(ids []string) ([]*model.Clip, error) {
	r.n.clips++
	if r.err != nil {
		return nil, r.err
	}
	rows, err := r.MockClipRepository.FindByIDs(ids)
	slices.Reverse(rows)
	return rows, err
}

type countingClipNotes struct {
	*testutil.MockClipNoteRepository
	n *countingClipReads
}

func (r countingClipNotes) CountByClip(id string) (int64, error) {
	r.n.notes++
	return r.MockClipNoteRepository.CountByClip(id)
}

func (r countingClipNotes) CountByClips(ids []string) (map[string]int64, error) {
	r.n.notes++
	return r.MockClipNoteRepository.CountByClips(ids)
}

type countingClipFavorites struct {
	*testutil.MockClipFavoriteRepository
	n     *countingClipReads
	order []string // clip ids ListByUser returns, in this order
}

func (r countingClipFavorites) ListByUser(userID string) ([]*model.ClipFavorite, error) {
	var out []*model.ClipFavorite
	for _, id := range r.order {
		out = append(out, &model.ClipFavorite{UserID: userID, ClipID: id})
	}
	return out, nil
}

func (r countingClipFavorites) Exists(userID, clipID string) (bool, error) {
	r.n.favorites++
	return r.MockClipFavoriteRepository.Exists(userID, clipID)
}

func (r countingClipFavorites) CountByClip(id string) (int64, error) {
	r.n.favorites++
	return r.MockClipFavoriteRepository.CountByClip(id)
}

func (r countingClipFavorites) CountByClips(ids []string) (map[string]int64, error) {
	r.n.favorites++
	return r.MockClipFavoriteRepository.CountByClips(ids)
}

func (r countingClipFavorites) ListFavoritedClipIDs(userID string, ids []string) ([]string, error) {
	r.n.favorites++
	return r.MockClipFavoriteRepository.ListFavoritedClipIDs(userID, ids)
}

type countingClipUsers struct {
	*testutil.MockUserRepository
	n *countingClipReads
}

func (r countingClipUsers) FindByID(id string) (*model.User, error) {
	r.n.users++
	return r.MockUserRepository.FindByID(id)
}

func (r countingClipUsers) FindManyByIDs(ids []string) ([]*model.User, error) {
	r.n.users++
	return r.MockUserRepository.FindManyByIDs(ids)
}

// newClipListEnv seeds n clips of "me" (c<i>, i notes, favorited by me when i
// is odd and always by one other user) and n clips of other owners (o<i>).
func newClipListEnv(t *testing.T, n int, clipErr error) (*Handler, *countingClipReads) {
	t.Helper()
	reads := &countingClipReads{}
	clips := testutil.NewMockClipRepository()
	notes := testutil.NewMockClipNoteRepository()
	favs := testutil.NewMockClipFavoriteRepository()
	users := testutil.NewMockUserRepository()
	users.Users["me"] = &model.User{ID: "me", Username: "me"}
	var order []string
	for i := range n {
		mine, others, owner := fmt.Sprintf("c%02d", i), fmt.Sprintf("o%02d", i), fmt.Sprintf("owner%02d", i)
		clips.Clips[mine] = &model.Clip{ID: mine, UserID: "me"}
		clips.Clips[others] = &model.Clip{ID: others, UserID: owner} // 非公開でも返す
		if i > 0 {                                                   // 先頭の所有者は引けない
			users.Users[owner] = &model.User{ID: owner, Username: owner}
		}
		for j := range i {
			require.NoError(t, notes.Create(&model.ClipNote{ID: fmt.Sprintf("%s-%d", mine, j), ClipID: mine}))
		}
		require.NoError(t, notes.Create(&model.ClipNote{ID: others, ClipID: others}))
		require.NoError(t, favs.Create(&model.ClipFavorite{UserID: "x", ClipID: mine}))
		if i%2 == 1 {
			require.NoError(t, favs.Create(&model.ClipFavorite{UserID: "me", ClipID: mine}))
		}
		order = append(order, others, "gone"+mine, mine)
	}
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := coreclip.NewService(countingClipRepo{clips, reads, clipErr}, countingClipNotes{notes, reads}, testutil.NewMockNoteRepository(), idGen, nil, nil)
	h := NewHandler(svc, idGen, nil, nil, nil, nil, nil, nil)
	h.SetFavoriteRepo(countingClipFavorites{favs, reads, order})
	h.userRepo = countingClipUsers{users, reads}
	return h, reads
}

func clipRows(t *testing.T, fn func(*echo.Context) error) (int, []map[string]any) {
	t.Helper()
	c, rec := newReq(t, `{"limit":100}`)
	setUser(c, "me")
	require.NoError(t, fn(c))
	var rows []map[string]any
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
	}
	return rec.Code, rows
}

func assertOwnClip(t *testing.T, row map[string]any, i int) {
	t.Helper()
	assert.Equal(t, fmt.Sprintf("c%02d", i), row["id"])
	assert.EqualValues(t, i, row["notesCount"])
	assert.EqualValues(t, 1+i%2, row["favoritedCount"])
	assert.Equal(t, i%2 == 1, row["isFavorited"])
	assert.Equal(t, "me", row["user"].(map[string]any)["id"])
}

// クリップの一覧は、件数・お気に入り・所有者を、クリップの件数によらず1回ずつで
// 引く (#4587)。
func TestClipLists_LookupsDoNotGrowWithClips(t *testing.T) {
	for _, n := range []int{2, 9} {
		h, reads := newClipListEnv(t, n, nil)
		code, rows := clipRows(t, h.List)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, rows, n)
		slices.SortFunc(rows, func(a, b map[string]any) int {
			if a["id"].(string) < b["id"].(string) {
				return -1
			}
			return 1
		})
		for i, r := range rows {
			assertOwnClip(t, r, i)
		}
		assert.Equal(t, countingClipReads{notes: 1, favorites: 2, users: 1}, *reads, "clips/list %d件", n)

		h, reads = newClipListEnv(t, n, nil)
		code, rows = clipRows(t, h.MyFavorites)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, rows, 2*n, "お気に入りの順のまま、消えたクリップだけを飛ばす")
		for i := range n {
			other := rows[2*i]
			assert.Equal(t, fmt.Sprintf("o%02d", i), other["id"])
			assert.NotContains(t, other, "notesCount", "他人のクリップの件数は出さない")
			assert.EqualValues(t, 0, other["favoritedCount"])
			assert.Equal(t, false, other["isFavorited"])
			if i == 0 {
				assert.Nil(t, other["user"])
			} else {
				assert.Equal(t, fmt.Sprintf("owner%02d", i), other["user"].(map[string]any)["id"])
			}
			assertOwnClip(t, rows[2*i+1], i)
		}
		assert.Equal(t, countingClipReads{clips: 1, notes: 1, favorites: 2, users: 1}, *reads, "clips/my-favorites %d件", n)
	}

	// 障害を、お気に入りが無いことと区別できるようにする。
	h, _ := newClipListEnv(t, 2, errors.New("db down"))
	code, _ := clipRows(t, h.MyFavorites)
	assert.Equal(t, http.StatusInternalServerError, code)
}
