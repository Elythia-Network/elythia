// Package clipextras reads the viewer-dependent fields of a list of clips
// (notesCount / favoritedCount / isFavorited) with one query each.
package clipextras

import (
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
)

// Favorites is the batch part of repository.ClipFavoriteRepository.
type Favorites interface {
	CountByClips(clipIDs []string) (map[string]int64, error)
	ListFavoritedClipIDs(userID string, clipIDs []string) ([]string, error)
}

// CountNotes returns the number of notes per clip. A clip without notes may be
// missing from the map.
type CountNotes func(clipIDs []string) (map[string]int64, error)

// Load reads the extras of clips and returns a function that gives the extras
// of one of them.
//
// upstream ClipEntityService.pack 同様、favoritedCount は実カウント、isFavorited は
// 認証 viewer のみ、notesCount は owner 閲覧時のみ出す (#1562)。clip.notesCount 列は
// upstream に無く TS 製 DB では生えないため、clip_note を実カウントする (#2243)。
// countNotes / favorites が nil のときと引けなかったときは、notesCount を省き、
// favoritedCount を 0、isFavorited を false にする (clip 自体は返す)。
func Load(clips []*model.Clip, viewer *model.User, countNotes CountNotes, favorites Favorites) func(*model.Clip) entity.ClipExtras {
	var ids, ownIDs []string
	for _, cl := range clips {
		ids = append(ids, cl.ID)
		if viewer != nil && viewer.ID == cl.UserID {
			ownIDs = append(ownIDs, cl.ID)
		}
	}

	var notes, favorited map[string]int64
	notesKnown := false
	if countNotes != nil && len(ownIDs) > 0 {
		if m, err := countNotes(ownIDs); err == nil {
			notes, notesKnown = m, true
		}
	}
	mine := map[string]bool{}
	if favorites != nil && len(ids) > 0 {
		if m, err := favorites.CountByClips(ids); err == nil {
			favorited = m
		}
		if viewer != nil {
			if found, err := favorites.ListFavoritedClipIDs(viewer.ID, ids); err == nil {
				for _, id := range found {
					mine[id] = true
				}
			}
		}
	}

	return func(cl *model.Clip) entity.ClipExtras {
		extras := entity.ClipExtras{FavoritedCount: favorited[cl.ID]}
		if viewer == nil {
			return extras
		}
		if notesKnown && viewer.ID == cl.UserID {
			n := int(notes[cl.ID])
			extras.NotesCount = &n
		}
		fav := mine[cl.ID]
		extras.IsFavorited = &fav
		return extras
	}
}
