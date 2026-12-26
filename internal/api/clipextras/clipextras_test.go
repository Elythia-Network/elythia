package clipextras

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

type stubFavorites struct {
	countErr, listErr error
	calls             int
}

func (s *stubFavorites) CountByClips([]string) (map[string]int64, error) {
	s.calls++
	return map[string]int64{"mine": 2}, s.countErr
}

func (s *stubFavorites) ListFavoritedClipIDs(string, []string) ([]string, error) {
	s.calls++
	return []string{"mine"}, s.listErr
}

func TestLoad(t *testing.T) {
	mine := &model.Clip{ID: "mine", UserID: "me"}
	other := &model.Clip{ID: "other", UserID: "them"}
	clips := []*model.Clip{mine, other}
	me := &model.User{ID: "me"}
	down := errors.New("db down")
	notes := func(ids []string) (map[string]int64, error) {
		assert.Equal(t, []string{"mine"}, ids, "自分のクリップだけを数える")
		return map[string]int64{"mine": 5}, nil
	}

	t.Run("owner", func(t *testing.T) {
		of := Load(clips, me, notes, &stubFavorites{})
		require.NotNil(t, of(mine).NotesCount)
		assert.Equal(t, 5, *of(mine).NotesCount)
		assert.EqualValues(t, 2, of(mine).FavoritedCount)
		assert.True(t, *of(mine).IsFavorited)
		assert.Nil(t, of(other).NotesCount)
		assert.Zero(t, of(other).FavoritedCount)
		assert.False(t, *of(other).IsFavorited)
	})
	t.Run("anonymous", func(t *testing.T) {
		favs := &stubFavorites{}
		of := Load(clips, nil, notes, favs)
		assert.Nil(t, of(mine).NotesCount)
		assert.Nil(t, of(mine).IsFavorited)
		assert.EqualValues(t, 2, of(mine).FavoritedCount)
		assert.Equal(t, 1, favs.calls)
	})
	t.Run("lookup failures keep the clip", func(t *testing.T) {
		of := Load(clips, me, func([]string) (map[string]int64, error) { return nil, down }, &stubFavorites{countErr: down, listErr: down})
		assert.Nil(t, of(mine).NotesCount, "数えられなければ0でなく省く")
		assert.Zero(t, of(mine).FavoritedCount)
		assert.False(t, *of(mine).IsFavorited)
	})
	t.Run("not wired", func(t *testing.T) {
		of := Load(clips, me, nil, nil)
		assert.Nil(t, of(mine).NotesCount)
		assert.Zero(t, of(mine).FavoritedCount)
		assert.False(t, *of(mine).IsFavorited)
	})
	t.Run("no notes reads as zero", func(t *testing.T) {
		of := Load(clips, me, func([]string) (map[string]int64, error) { return nil, nil }, nil)
		require.NotNil(t, of(mine).NotesCount)
		assert.Zero(t, *of(mine).NotesCount)
	})
	t.Run("no clips, no queries", func(t *testing.T) {
		favs := &stubFavorites{}
		Load(nil, me, func([]string) (map[string]int64, error) { t.Error("数えない"); return nil, nil }, favs)
		assert.Zero(t, favs.calls)
	})
}
