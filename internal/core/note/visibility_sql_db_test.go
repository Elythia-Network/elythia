package note_test

import (
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// visibilityFixture holds the users and notes of TestListVisibilityMatchesCanSeeNote.
type visibilityFixture struct {
	viewer, followed, other, reactor, listID string
	notes                                    []*model.Note
}

// seedVisibilityFixture stores every combination of author (followed by the
// viewer, not followed, the viewer), visibility, and whether the viewer is
// mentioned, a recipient, or the reply target. The reactor reacts to every
// note, and the viewer has a list of the three authors.
func seedVisibilityFixture(t *testing.T, db *gorm.DB) visibilityFixture {
	t.Helper()
	f := visibilityFixture{
		viewer: "u_vsql_v", followed: "u_vsql_f", other: "u_vsql_o", reactor: "u_vsql_r", listID: "l_vsql",
	}
	users := []string{f.viewer, f.followed, f.other, f.reactor}
	cleanup := func() {
		db.Exec(`DELETE FROM "user_list_membership" WHERE "userListId" = ?`, f.listID)
		db.Exec(`DELETE FROM "user_list" WHERE id = ?`, f.listID)
		db.Exec(`DELETE FROM "note_reaction" WHERE "userId" = ?`, f.reactor)
		db.Exec(`DELETE FROM "following" WHERE "followerId" = ?`, f.viewer)
		db.Exec(`DELETE FROM "note" WHERE "userId" IN ?`, users)
		db.Exec(`DELETE FROM "user" WHERE id IN ?`, users)
	}
	cleanup()
	t.Cleanup(cleanup)
	for _, id := range users {
		require.NoError(t, db.Create(&model.User{ID: id, Username: id, UsernameLower: id, AvatarDecorations: datatypes.JSON([]byte("[]"))}).Error)
	}
	require.NoError(t, db.Create(&model.Following{ID: "fo_vsql", FollowerID: f.viewer, FolloweeID: f.followed}).Error)

	base := &model.Note{ID: "n_vsql_base", UserID: f.viewer, Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}"))}
	require.NoError(t, db.Create(base).Error)

	i := 0
	for _, author := range []string{f.followed, f.other, f.viewer} {
		for _, vis := range []model.NoteVisibility{model.NoteVisibilityPublic, model.NoteVisibilityHome, model.NoteVisibilityFollowers, model.NoteVisibilitySpecified} {
			for _, mentioned := range []bool{false, true} {
				for _, recipient := range []bool{false, true} {
					for _, reply := range []bool{false, true} {
						i++
						n := &model.Note{
							ID:             fmt.Sprintf("n_vsql_%03d", i),
							UserID:         author,
							Visibility:     vis,
							Mentions:       model.StringArray{},
							VisibleUserIDs: model.StringArray{},
							Reactions:      datatypes.JSON([]byte("{}")),
						}
						if mentioned {
							n.Mentions = model.StringArray{f.viewer}
						}
						if recipient {
							n.VisibleUserIDs = model.StringArray{f.viewer}
						}
						if reply {
							n.ReplyID = &base.ID
							n.ReplyUserID = &f.viewer
						}
						require.NoError(t, db.Create(n).Error)
						require.NoError(t, db.Create(&model.NoteReaction{ID: fmt.Sprintf("r_vsql_%03d", i), UserID: f.reactor, NoteID: n.ID, Reaction: "👍"}).Error)
						f.notes = append(f.notes, n)
					}
				}
			}
		}
	}
	require.NoError(t, db.Create(&model.UserList{ID: f.listID, UserID: f.viewer, Name: "vsql"}).Error)
	for j, member := range []string{f.followed, f.other, f.viewer} {
		require.NoError(t, db.Create(&model.UserListMembership{ID: fmt.Sprintf("m_vsql_%d", j), UserListID: f.listID, UserID: member, WithReplies: true}).Error)
	}
	return f
}

// The SQL of the list paths (users/notes, the reactions of a user, the list
// timeline) shows the viewer exactly the notes core/note.CanSeeNoteFunc does,
// over every combination of author, visibility, mention, recipient and reply
// target. A specified note that only mentions the viewer in its text is not
// visible.
func TestListVisibilityMatchesCanSeeNote(t *testing.T) {
	db := requireCreateDB(t)
	f := seedVisibilityFixture(t, db)
	viewer := &model.User{ID: f.viewer}
	follows := func(viewerID, authorID string) bool { return viewerID == f.viewer && authorID == f.followed }

	want := map[string]bool{}
	for _, n := range f.notes {
		if note.CanSeeNoteFunc(viewer, n, follows) {
			want[n.ID] = true
		}
	}
	// 対照: 本文でメンションされただけの specified が CanSeeNoteFunc で見えないこと。
	for _, n := range f.notes {
		if n.Visibility == model.NoteVisibilitySpecified && len(n.Mentions) > 0 && len(n.VisibleUserIDs) == 0 && n.UserID != f.viewer {
			require.False(t, want[n.ID], "%s: mention-only specified note", n.ID)
		}
	}

	ids := func(notes []*model.Note) map[string]bool {
		out := map[string]bool{}
		for _, n := range notes {
			if n.ID != "n_vsql_base" {
				out[n.ID] = true
			}
		}
		return out
	}

	noteRepo := repository.NewNoteRepository(db)
	t.Run("users/notes", func(t *testing.T) {
		got := map[string]bool{}
		for _, author := range []string{f.followed, f.other, f.viewer} {
			rows, err := noteRepo.ListByUserIDFiltered(author, f.viewer, "", "", 100, false, true, true, true)
			require.NoError(t, err)
			for id := range ids(rows) {
				got[id] = true
			}
		}
		assert.Equal(t, want, got)
	})

	t.Run("reactions of a user", func(t *testing.T) {
		rows, err := repository.NewNoteReactionRepository(db).ListByUserID(f.reactor, f.viewer, "", "", 100)
		require.NoError(t, err)
		got := map[string]bool{}
		for _, r := range rows {
			got[r.NoteID] = true
		}
		assert.Equal(t, want, got)
	})

	t.Run("list timeline", func(t *testing.T) {
		rows, err := noteRepo.ListByUserList(f.listID, 100, "", "", model.TimelineDBFilter{ViewerID: f.viewer})
		require.NoError(t, err)
		assert.Equal(t, want, ids(rows))
	})
}
