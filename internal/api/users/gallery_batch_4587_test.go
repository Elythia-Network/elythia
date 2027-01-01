package users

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

// ギャラリーの一覧は、ファイルといいねを、投稿の件数によらず1回ずつで引く (#4587)。
func TestGalleryPosts_LookupsDoNotGrowWithPosts(t *testing.T) {
	viewer := &model.User{ID: "viewer"}
	even := func(i int) bool { return i%2 == 0 }
	run := func(gallery *countingGalleryRepo, drive *countingDriveRepo, viewer *model.User) []map[string]any {
		h, _ := newTestHandler(t)
		h.SetGalleryRepo(gallery)
		h.SetDriveFileRepo(drive)
		rec := postStub(h.GalleryPosts, `{"userId":"owner"}`, viewer)
		require.Equal(t, http.StatusOK, rec.Code)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
		return rows
	}
	for _, n := range []int{2, 12} {
		gallery, drive := seedGalleryPosts(n)
		assertGalleryRows(t, run(gallery, drive, viewer), n, even)
		assert.Equal(t, 1, gallery.likeCalls, "%d件", n)
		assert.Equal(t, 1, drive.calls, "%d件", n)
	}

	// 未ログインならいいねを引かず、isLikedを出さない。
	gallery, drive := seedGalleryPosts(2)
	assertGalleryRows(t, run(gallery, drive, nil), 2, nil)
	assert.Zero(t, gallery.likeCalls)

	// いいねを引けなかったときは、isLikedをfalseにして返す。
	gallery, drive = seedGalleryPosts(2)
	gallery.likeErr = errors.New("db down")
	assertGalleryRows(t, run(gallery, drive, viewer), 2, func(int) bool { return false })

	// ファイルを引けなかったときは、filesを空にせず失敗する (#4676)。
	drive.err = errors.New("db down")
	h, _ := newTestHandler(t)
	h.SetGalleryRepo(gallery)
	h.SetDriveFileRepo(drive)
	assert.Equal(t, http.StatusInternalServerError, postStub(h.GalleryPosts, `{"userId":"owner"}`, viewer).Code)

	// 投稿が無ければ、どちらも引かない。
	gallery, drive = seedGalleryPosts(0)
	assert.Empty(t, run(gallery, drive, viewer))
	assert.Zero(t, gallery.likeCalls+drive.calls)
}
