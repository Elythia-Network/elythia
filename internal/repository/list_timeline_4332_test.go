package repository

import (
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestNoteRepository_ListByUserList_MergesMembersInIDOrder checks that the
// per-member form (#4332) still returns the list's notes in one id order with
// the limit applied to the whole list, newest first and, with sinceID, oldest
// first.
func TestNoteRepository_ListByUserList_MergesMembersInIDOrder(t *testing.T) {
	repo := NewNoteRepository(testDB)
	viewer := insertTestUser(t, "ulo_v", "uloV")
	defer cleanupUser(t, viewer.ID)
	a := insertTestUser(t, "ulo_a", "uloA")
	defer cleanupUser(t, a.ID)
	b := insertTestUser(t, "ulo_b", "uloB")
	defer cleanupUser(t, b.ID)

	listID := "ulo_list"
	require.NoError(t, testDB.Create(&model.UserList{ID: listID, UserID: viewer.ID, Name: "l"}).Error)
	defer testDB.Exec(`DELETE FROM "user_list" WHERE id = ?`, listID)
	for _, m := range []*model.UserListMembership{
		{ID: "ulo_mem_a", UserListID: listID, UserID: a.ID},
		{ID: "ulo_mem_b", UserListID: listID, UserID: b.ID},
	} {
		require.NoError(t, testDB.Create(m).Error)
		defer testDB.Exec(`DELETE FROM "user_list_membership" WHERE id = ?`, m.ID)
	}
	// 2人のノートをid順に交互に置き、Aにだけ古いノートを多く持たせる。
	ids := map[string]string{
		"ulo_n1": a.ID, "ulo_n2": a.ID, "ulo_n3": a.ID, "ulo_n4": b.ID,
		"ulo_n5": a.ID, "ulo_n6": b.ID, "ulo_n7": a.ID, "ulo_n8": b.ID,
	}
	for id, user := range ids {
		require.NoError(t, testDB.Create(&model.Note{ID: id, UserID: user, Visibility: "public"}).Error)
		defer testDB.Exec(`DELETE FROM "note" WHERE id = ?`, id)
	}
	idsOf := func(ns []*model.Note) []string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = n.ID
		}
		return out
	}

	got, err := repo.ListByUserList(listID, 3, "", "", model.TimelineDBFilter{ViewerID: viewer.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{"ulo_n8", "ulo_n7", "ulo_n6"}, idsOf(got), "新しい順に、リスト全体で3件")

	got, err = repo.ListByUserList(listID, 3, "", "ulo_n6", model.TimelineDBFilter{ViewerID: viewer.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{"ulo_n5", "ulo_n4", "ulo_n3"}, idsOf(got), "untilIdより前を新しい順に3件")

	// Aはulo_n1より後に4件(n2/n3/n5/n7)を持ち、limitの3件を超える。内側を
	// 新しい順に引くと、Aの分はn7/n5/n3になってn2を取りこぼす。
	got, err = repo.ListByUserList(listID, 3, "ulo_n1", "", model.TimelineDBFilter{ViewerID: viewer.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{"ulo_n2", "ulo_n3", "ulo_n4"}, idsOf(got), "sinceIdより後を古い順に3件")
}

// listTimelineHandlerFilter is the filter the notes/user-list-timeline handler
// passes (internal/api/notes/handler_extra.go): the mute and renote-mute
// subqueries and the block, instance and channel mute lists.
func listTimelineHandlerFilter(viewerID string) model.TimelineDBFilter {
	return model.TimelineDBFilter{
		ViewerID:                viewerID,
		UseMutingSubquery:       true,
		UseRenoteMutingSubquery: true,
		MutedChannelIDs:         []string{"ulh_muted_ch"},
		BlockerIDs:              []string{"ulh_blocker"},
		MutedInstances:          []string{"muted.example"},
	}
}

// TestNoteRepository_ListByUserList_GenericPlanReadsPerMember checks that,
// under the generic plan pgx's reused prepared statements switch to and with
// the handler's filter, the list timeline still reads each member's newest
// notes through note ("userId", id DESC) and merges them (a Limit inside the
// per-member scan and one outside), instead of reading every member note and
// sorting (#4332).
//
// It plans on a dedicated schema at the latest migration with only that
// index left on note, as the shared schema's statistics depend on what other
// tests inserted (the planner chose note_pkey there once in CI).
func TestNoteRepository_ListByUserList_GenericPlanReadsPerMember(t *testing.T) {
	db, m := openPerfIndexSchema(t, "listtl4332")
	require.NoError(t, runMigrate(m.Up))
	// 共通の schema では、他のテストが入れた行で統計が変わり、主キーの逆順を選ぶことが
	// あった (CI で 1 回)。note の索引をこの索引だけにし、問い合わせの形がこの索引で
	// メンバーごとに引けるかだけを見る。
	keepOnlyIndexes(t, db, "note", []string{"IDX_724b311e6f883751f261ebe378"})
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		_, err := NewNoteRepository(s).ListByUserList("ulgp_list", 10, "", "", listTimelineHandlerFilter("ulgp_v"))
		require.NoError(t, err)
	})
	require.Contains(t, sql, "LATERAL", "メンバーごとのLATERALの形になっていない")
	require.Contains(t, sql, `"muting"`, "handlerと同じミュートの副問い合わせが入っていない")
	plan := genericPlan(t, db, sql, vars)
	assert.GreaterOrEqual(t, strings.Count(plan, "Limit"), 2, "メンバーごとに上から引く形になっていない:\n%s", plan)
	assert.Contains(t, plan, "Nested Loop", "メンバーごとに引いていない:\n%s", plan)
	assert.Contains(t, plan, "IDX_724b311e6f883751f261ebe378", "メンバーのノートを (userId, id DESC) で引いていない:\n%s", plan)
	// 索引の名前だけでなく、メンバーの userId を条件にして引いていること (条件なしで
	// 索引全体を読む計画でも名前は出る)。
	assert.Regexp(t, `Index Cond: .*"userId"\)::text = \(m\."userId"\)`, plan, "メンバーの userId で索引を引いていない:\n%s", plan)
	assert.NotRegexp(t, `Seq Scan on note\b`, plan, "note を全部読む:\n%s", plan)
}

// TestNoteRepository_ListByUserList_HandlerFilter checks the per-member form
// with the handler's filter: the inner mute subquery (alias m) does not
// shadow the list membership (alias m) that withReplies reads, a muted
// member's notes are left out, and a member's reply to a third party shows
// only while that member's withReplies is on (#4332).
func TestNoteRepository_ListByUserList_HandlerFilter(t *testing.T) {
	repo := NewNoteRepository(testDB)
	viewer := insertTestUser(t, "ulh_v", "ulhV")
	defer cleanupUser(t, viewer.ID)
	muted := insertTestUser(t, "ulh_mu", "ulhMu")
	defer cleanupUser(t, muted.ID)
	member := insertTestUser(t, "ulh_me", "ulhMe")
	defer cleanupUser(t, member.ID)
	third := insertTestUser(t, "ulh_th", "ulhTh")
	defer cleanupUser(t, third.ID)

	listID := "ulh_list"
	require.NoError(t, testDB.Create(&model.UserList{ID: listID, UserID: viewer.ID, Name: "l"}).Error)
	defer testDB.Exec(`DELETE FROM "user_list" WHERE id = ?`, listID)
	for _, m := range []*model.UserListMembership{
		{ID: "ulh_mem_mu", UserListID: listID, UserID: muted.ID},
		{ID: "ulh_mem_me", UserListID: listID, UserID: member.ID},
	} {
		require.NoError(t, testDB.Create(m).Error)
		defer testDB.Exec(`DELETE FROM "user_list_membership" WHERE id = ?`, m.ID)
	}
	require.NoError(t, testDB.Create(&model.Muting{ID: "ulh_mute", MuterID: viewer.ID, MuteeID: muted.ID}).Error)
	defer testDB.Exec(`DELETE FROM "muting" WHERE id = ?`, "ulh_mute")

	thirdNote := &model.Note{ID: "ulh_n0", UserID: third.ID, Visibility: "public"}
	require.NoError(t, testDB.Create(thirdNote).Error)
	defer testDB.Exec(`DELETE FROM "note" WHERE id = ?`, thirdNote.ID)
	replyID, replyUserID := thirdNote.ID, third.ID
	for _, n := range []*model.Note{
		{ID: "ulh_n1", UserID: muted.ID, Visibility: "public"},
		{ID: "ulh_n2", UserID: member.ID, Visibility: "public"},
		{ID: "ulh_n3", UserID: member.ID, Visibility: "public", ReplyID: &replyID, ReplyUserID: &replyUserID},
	} {
		require.NoError(t, testDB.Create(n).Error)
		defer testDB.Exec(`DELETE FROM "note" WHERE id = ?`, n.ID)
	}
	idsOf := func(ns []*model.Note) []string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = n.ID
		}
		return out
	}

	got, err := repo.ListByUserList(listID, 10, "", "", listTimelineHandlerFilter(viewer.ID))
	require.NoError(t, err)
	assert.Equal(t, []string{"ulh_n2"}, idsOf(got), "ミュートした人のノートと、第三者への返信は出ない")

	require.NoError(t, testDB.Model(&model.UserListMembership{}).Where("id = ?", "ulh_mem_me").Update("withReplies", true).Error)
	got, err = repo.ListByUserList(listID, 10, "", "", listTimelineHandlerFilter(viewer.ID))
	require.NoError(t, err)
	assert.Equal(t, []string{"ulh_n3", "ulh_n2"}, idsOf(got), "withRepliesを有効にしたメンバーの返信は出る")
}
