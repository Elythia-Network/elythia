package users

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingClipReads counts the reads the clip list makes.
type countingClipReads struct{ notes, favorites int }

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
	n *countingClipReads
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

// users/clipsは、件数とお気に入りを、クリップの件数によらず1回ずつで引く (#4587)。
func TestClips_LookupsDoNotGrowWithClips(t *testing.T) {
	for _, n := range []int{2, 9} {
		for viewerID, want := range map[string]countingClipReads{
			"owner":  {notes: 1, favorites: 2},
			"viewer": {favorites: 2},
			"":       {favorites: 1},
		} {
			reads := &countingClipReads{}
			clips := testutil.NewMockClipRepository()
			notes := testutil.NewMockClipNoteRepository()
			favs := testutil.NewMockClipFavoriteRepository()
			for i := range n {
				id := fmt.Sprintf("c%02d", i)
				clips.Clips[id] = &model.Clip{ID: id, UserID: "owner", IsPublic: true}
				for j := range i {
					require.NoError(t, notes.Create(&model.ClipNote{ID: fmt.Sprintf("%s-%d", id, j), ClipID: id}))
				}
				if i%2 == 1 {
					require.NoError(t, favs.Create(&model.ClipFavorite{UserID: "viewer", ClipID: id}))
				}
			}
			h, _ := newTestHandler(t)
			h.SetClipRepo(clips)
			h.SetClipNoteRepo(countingClipNotes{notes, reads})
			h.SetClipFavoriteRepo(countingClipFavorites{favs, reads})
			var viewer *model.User
			if viewerID != "" {
				viewer = &model.User{ID: viewerID}
			}
			rec := postStub(h.Clips, `{"userId":"owner"}`, viewer)
			require.Equal(t, http.StatusOK, rec.Code)
			var rows []map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
			require.Len(t, rows, n)
			for _, r := range rows {
				var i int
				_, err := fmt.Sscanf(r["id"].(string), "c%d", &i)
				require.NoError(t, err)
				assert.EqualValues(t, i%2, r["favoritedCount"])
				if viewerID == "owner" {
					assert.EqualValues(t, i, r["notesCount"])
				} else {
					assert.NotContains(t, r, "notesCount")
				}
				if viewerID == "" {
					assert.NotContains(t, r, "isFavorited")
				} else {
					assert.Equal(t, viewerID == "viewer" && i%2 == 1, r["isFavorited"])
				}
			}
			assert.Equal(t, want, *reads, "閲覧者%q %d件", viewerID, n)
		}
	}
}
