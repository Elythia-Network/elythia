package notehide

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
)

// investigatedNote is a public top-level note by "author" created at createdAt.
func investigatedNote(id, createdAt string, user entity.UserLite) entity.NoteEntity {
	return entity.NoteEntity{
		ID: id, UserID: "author", CreatedAt: createdAt, User: user, Visibility: "public",
		Text: heStr("body " + id), FileIDs: []string{}, Files: []any{}, VisibleUserIDs: []string{}, Mentions: []string{},
	}
}

// HideForInvestigation (#3424) ignores "make notes hidden before", hides the
// notes "make notes followers-only before" turns into followers-only notes
// even for a follower, and hides a note whose author preferences are unknown.
func TestHideForInvestigation_TopLevel(t *testing.T) {
	viewer := &model.User{ID: "viewer"}
	hour := -3600
	old := "2020-01-01T00:00:00.000Z"
	recent := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	packed := []entity.NoteEntity{
		investigatedNote("hiddenBefore", old, entity.UserLite{ID: "author", MakeNotesHiddenBefore: &hour}),
		investigatedNote("followersOnlyBefore", old, entity.UserLite{ID: "author", MakeNotesFollowersOnlyBefore: &hour}),
		investigatedNote("recentFollowersOnlyBefore", recent, entity.UserLite{ID: "author", MakeNotesFollowersOnlyBefore: &hour}),
		investigatedNote("plain", old, entity.UserLite{ID: "author"}),
		investigatedNote("unknownPrefs", old, entity.UserLite{}),
	}
	// 調べる人が対象をフォローしていても、時間で降格したものは伏せる。
	NewHider(followsRepo([2]string{"viewer", "author"}), nil).HideForInvestigation(viewer, packed)

	got := map[string]bool{}
	for _, n := range packed {
		got[n.ID] = n.IsHidden
	}
	assert.Equal(t, map[string]bool{
		"hiddenBefore":              false,
		"followersOnlyBefore":       true,
		"recentFollowersOnlyBefore": false,
		"plain":                     false,
		"unknownPrefs":              true,
	}, got)

	// 対照: 通常の判定は「古い投稿を隠す」で伏せる。
	normal := []entity.NoteEntity{investigatedNote("hiddenBefore", old, entity.UserLite{ID: "author", MakeNotesHiddenBefore: &hour})}
	NewHider(followsRepo([2]string{"viewer", "author"}), nil).HideEmbeds(viewer, normal)
	assert.True(t, normal[0].IsHidden)
}

// The embeds keep the normal gate for the moderator.
func TestHideForInvestigation_Embeds(t *testing.T) {
	viewer := &model.User{ID: "viewer"}
	packed := []entity.NoteEntity{noteWithRenote("p", followersEmbed("e", "stranger"))}
	packed[0].User = entity.UserLite{ID: "parent-author"}
	NewHider(followsRepo(), nil).HideForInvestigation(viewer, packed)
	assert.False(t, packed[0].IsHidden)
	assert.True(t, packed[0].Renote.IsHidden, "a followers-only embed of a user the moderator does not follow is hidden")
}
