package repository

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

// ListByUserIDForInvestigation (#3424) keeps the public and home notes only,
// like an anonymous viewer, but keeps the rows that refer to suspended or
// deleted authors and the notes in sensitive channels, which
// ListByUserIDFiltered drops.
func TestNoteRepository_ListByUserIDForInvestigation(t *testing.T) {
	repo := NewNoteRepository(testDB)
	owner := insertTestUser(t, "u_inv_o", "invowner")
	suspended := insertTestUser(t, "u_inv_s", "invsusp")
	deleted := insertTestUser(t, "u_inv_d", "invdel")
	defer cleanupUser(t, owner.ID)
	defer cleanupUser(t, suspended.ID)
	defer cleanupUser(t, deleted.ID)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isSuspended" = true WHERE id = ?`, suspended.ID).Error)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isDeleted" = true WHERE id = ?`, deleted.ID).Error)

	chOwner := owner.ID
	require.NoError(t, testDB.Create(&model.Channel{ID: "inv_sch", UserID: &chOwner, Name: "s", IsSensitive: true}).Error)
	defer testDB.Exec(`DELETE FROM "channel" WHERE id = 'inv_sch'`)
	sensitive := "inv_sch"

	txt := "hi"
	mkNote := func(n *model.Note) *model.Note {
		n.Text = &txt
		if n.Visibility == "" {
			n.Visibility = model.NoteVisibilityPublic
		}
		n.Reactions = datatypes.JSON([]byte("{}"))
		require.NoError(t, repo.Create(n))
		t.Cleanup(func() { cleanupNote(t, n.ID) })
		return n
	}
	susNote := mkNote(&model.Note{ID: "n_inv_sus", UserID: suspended.ID})
	delNote := mkNote(&model.Note{ID: "n_inv_del", UserID: deleted.ID})
	plain := mkNote(&model.Note{ID: "n_inv_plain", UserID: owner.ID})
	home := mkNote(&model.Note{ID: "n_inv_home", UserID: owner.ID, Visibility: model.NoteVisibilityHome})
	followers := mkNote(&model.Note{ID: "n_inv_fol", UserID: owner.ID, Visibility: model.NoteVisibilityFollowers})
	direct := mkNote(&model.Note{ID: "n_inv_dm", UserID: owner.ID, Visibility: model.NoteVisibilitySpecified})
	replyToSuspended := mkNote(&model.Note{ID: "n_inv_rep", UserID: owner.ID, ReplyID: &susNote.ID, ReplyUserID: &suspended.ID})
	quoteOfDeleted := mkNote(&model.Note{ID: "n_inv_qt", UserID: owner.ID, RenoteID: &delNote.ID, RenoteUserID: &deleted.ID})
	inSensitive := mkNote(&model.Note{ID: "n_inv_sch", UserID: owner.ID, ChannelID: &sensitive})

	ids := func(rows []*model.Note) map[string]bool {
		out := map[string]bool{}
		for _, n := range rows {
			out[n.ID] = true
		}
		return out
	}

	got, err := repo.ListByUserIDForInvestigation(owner.ID, "", "", 50, false, true, true, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		plain.ID: true, home.ID: true, replyToSuspended.ID: true, quoteOfDeleted.ID: true, inSensitive.ID: true,
	}, ids(got), "followers %s and direct %s stay out", followers.ID, direct.ID)

	// 対照: 通常の一覧はこの 3 件を落とす。
	normal, err := repo.ListByUserIDFiltered(owner.ID, "", "", "", 50, false, true, true, true)
	require.NoError(t, err)
	n := ids(normal)
	assert.False(t, n[replyToSuspended.ID])
	assert.False(t, n[quoteOfDeleted.ID])
	assert.False(t, n[inSensitive.ID])

	// with* は ListByUserIDFiltered と同じ意味を持つ。
	noChannel, err := repo.ListByUserIDForInvestigation(owner.ID, "", "", 50, false, true, true, false)
	require.NoError(t, err)
	assert.False(t, ids(noChannel)[inSensitive.ID])
	noReplies, err := repo.ListByUserIDForInvestigation(owner.ID, "", "", 50, false, false, true, true)
	require.NoError(t, err)
	assert.False(t, ids(noReplies)[replyToSuspended.ID])
}

// HasUserTargetedSince (#3424) matches the moderator, the type, info.userId
// and ids after sinceID.
func TestModerationLogRepository_HasUserTargetedSince(t *testing.T) {
	repo := NewModerationLogRepository(testDB)
	mod := insertTestUser(t, "u_inv_mlr", "invmlrmod")
	defer cleanupUser(t, mod.ID)
	defer testDB.Exec(`DELETE FROM "moderation_log" WHERE "userId" = ?`, mod.ID)
	gen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	now := time.Now()
	entryID := gen.Generate(now.Add(-5 * time.Minute))
	require.NoError(t, repo.Create(&model.ModerationLog{
		ID: entryID, UserID: mod.ID, Type: "viewUserNotes",
		Info: datatypes.JSON(`{"userId":"target","userUsername":"t","userHost":null}`),
	}))

	since := gen.Generate(now.Add(-10 * time.Minute))
	for _, tc := range []struct {
		name                       string
		moderator, logType, target string
		since                      string
		want                       bool
	}{
		{"match", mod.ID, "viewUserNotes", "target", since, true},
		{"older than since", mod.ID, "viewUserNotes", "target", gen.Generate(now.Add(-time.Minute)), false},
		{"since is the entry itself", mod.ID, "viewUserNotes", "target", entryID, false},
		{"another moderator", "someone", "viewUserNotes", "target", since, false},
		{"another type", mod.ID, "suspend", "target", since, false},
		{"another user", mod.ID, "viewUserNotes", "target2", since, false},
		{"NUL in the user", mod.ID, "viewUserNotes", "tar\x00get", since, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := repo.HasUserTargetedSince(tc.moderator, tc.logType, tc.target, tc.since)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
