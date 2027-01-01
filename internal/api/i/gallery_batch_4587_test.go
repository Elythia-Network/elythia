package i

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingGalleryRepo counts the like reads. Post p<i> is liked when i is even.
type countingGalleryRepo struct {
	stubGalleryRepo
	likeCalls int
	likeErr   error
}

func (r *countingGalleryRepo) ListLikedPostIDs(_ string, ids []string) ([]string, error) {
	r.likeCalls++
	if r.likeErr != nil {
		return nil, r.likeErr
	}
	var out []string
	for i, id := range ids {
		if i%2 == 0 {
			out = append(out, id)
		}
	}
	return out, nil
}

// countingDriveRepo counts the file reads.
type countingDriveRepo struct {
	*testutil.MockDriveFileRepository
	calls int
	err   error
}

func (r *countingDriveRepo) FindByIDs(ids []string) ([]*model.DriveFile, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.MockDriveFileRepository.FindByIDs(ids)
}

func seedGalleryPosts(n int) (*countingGalleryRepo, *countingDriveRepo) {
	gallery := &countingGalleryRepo{}
	drive := &countingDriveRepo{MockDriveFileRepository: testutil.NewMockDriveFileRepository()}
	drive.Files["shared"] = &model.DriveFile{ID: "shared", Name: "s.png", Type: "image/png"}
	for i := range n {
		own := fmt.Sprintf("f%02d", i)
		drive.Files[own] = &model.DriveFile{ID: own, Name: own, Type: "image/png"}
		p := &model.GalleryPost{ID: fmt.Sprintf("p%02d", i), UserID: "owner", Title: "t"}
		if i > 0 { // 先頭の投稿はファイルを持たない
			p.FileIDs = []string{own, "gone", "shared"}
		}
		gallery.posts = append(gallery.posts, p)
		gallery.likes = append(gallery.likes, &model.GalleryLike{ID: "l" + p.ID, UserID: stubUser.ID, PostID: p.ID})
	}
	return gallery, drive
}

func assertGalleryRows(t *testing.T, posts []map[string]any, n int, wantLiked func(i int) bool) {
	t.Helper()
	require.Len(t, posts, n)
	for i, p := range posts {
		assert.Equal(t, fmt.Sprintf("p%02d", i), p["id"])
		if wantLiked != nil {
			assert.Equal(t, wantLiked(i), p["isLiked"], "p%02d", i)
		} else {
			assert.NotContains(t, p, "isLiked")
		}
		got := []string{}
		for _, f := range p["files"].([]any) {
			got = append(got, f.(map[string]any)["id"].(string))
		}
		want := []string{}
		if i > 0 {
			want = []string{fmt.Sprintf("f%02d", i), "shared"}
		}
		assert.Equal(t, want, got, "fileIdsの順で、消えたファイルは飛ばす")
	}
}

// 自分の投稿といいねの一覧は、ファイルといいねを、件数によらず1回ずつで引く (#4587)。
func TestGalleryLists_LookupsDoNotGrowWithPosts(t *testing.T) {
	even := func(i int) bool { return i%2 == 0 }
	always := func(int) bool { return true }
	run := func(gallery *countingGalleryRepo, drive *countingDriveRepo, likes bool) []map[string]any {
		h, _ := newExtraHandler(t)
		h.SetGalleryRepo(gallery)
		h.SetDriveFileRepo(drive)
		fn := h.GalleryPosts
		if likes {
			fn = h.GalleryLikes
		}
		rec := postExtra(fn, `{}`, stubUser)
		require.Equal(t, http.StatusOK, rec.Code)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
		if likes {
			for i, r := range rows {
				rows[i] = r["post"].(map[string]any)
			}
		}
		return rows
	}
	for _, n := range []int{2, 12} {
		gallery, drive := seedGalleryPosts(n)
		assertGalleryRows(t, run(gallery, drive, false), n, even)
		assert.Equal(t, 1, gallery.likeCalls, "%d件", n)
		assert.Equal(t, 1, drive.calls, "%d件", n)

		gallery, drive = seedGalleryPosts(n)
		assertGalleryRows(t, run(gallery, drive, true), n, always)
		assert.Equal(t, 1, drive.calls, "%d件", n)
	}

	// いいねを引けなかったときは、isLikedをfalseにして返す。
	gallery, drive := seedGalleryPosts(2)
	gallery.likeErr = errors.New("db down")
	assertGalleryRows(t, run(gallery, drive, false), 2, func(int) bool { return false })

	// ファイルを引けなかったときは、filesを空にせず失敗する (#4676)。
	drive.err = errors.New("db down")
	h, _ := newExtraHandler(t)
	h.SetGalleryRepo(gallery)
	h.SetDriveFileRepo(drive)
	assert.Equal(t, http.StatusInternalServerError, postExtra(h.GalleryPosts, `{}`, stubUser).Code)
	assert.Equal(t, http.StatusInternalServerError, postExtra(h.GalleryLikes, `{}`, stubUser).Code)

	// 投稿が無ければ、どちらも引かない。
	gallery, drive = seedGalleryPosts(0)
	assert.Empty(t, run(gallery, drive, false))
	assert.Zero(t, gallery.likeCalls+drive.calls)
}
