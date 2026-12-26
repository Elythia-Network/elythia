package repository

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/model"
)

// 1件ずつ引いていた箇所をまとめて引くためのメソッド (#4587)。1件ずつの版と同じ答えに
// なること、無い行・重複・空・列に入らない値・DBの障害の扱いを、実DBで確かめる。

// canceledDB returns a handle on which every query fails.
func canceledDB() *gorm.DB {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return testDB.WithContext(ctx)
}

// createRows inserts rows and fails the test when any insert fails.
func createRows(t *testing.T, rows ...any) {
	t.Helper()
	for _, r := range rows {
		require.NoError(t, testDB.Create(r).Error)
	}
}

func TestAnnouncementRepository_ListReadIDs(t *testing.T) {
	repo := NewAnnouncementRepository(testDB)
	reader := insertTestUser(t, "br_ann_u1", "brannu1")
	other := insertTestUser(t, "br_ann_u2", "brannu2")
	t.Cleanup(func() { cleanupUser(t, reader.ID); cleanupUser(t, other.ID) })
	for _, id := range []string{"br_ann_1", "br_ann_2", "br_ann_3"} {
		cleanupAnnouncement(t, id)
		require.NoError(t, repo.Create(&model.Announcement{ID: id, Title: "t", Text: "t", Icon: "info", Display: "normal", IsActive: true}))
		t.Cleanup(func() { cleanupAnnouncement(t, id) })
	}
	require.NoError(t, repo.MarkRead(&model.AnnouncementRead{ID: "br_anr_1", UserID: reader.ID, AnnouncementID: "br_ann_1"}))
	require.NoError(t, repo.MarkRead(&model.AnnouncementRead{ID: "br_anr_2", UserID: reader.ID, AnnouncementID: "br_ann_3"}))
	require.NoError(t, repo.MarkRead(&model.AnnouncementRead{ID: "br_anr_3", UserID: other.ID, AnnouncementID: "br_ann_2"}))

	got, err := repo.ListReadIDs(reader.ID, []string{"br_ann_1", "br_ann_1", "br_ann_2", "missing", "a\x00b"})
	require.NoError(t, err)
	assert.Equal(t, []string{"br_ann_1"}, got, "渡したidのうち、本人が読んだものだけ")

	for _, ids := range [][]string{nil, {"a\x00b"}} {
		got, err = repo.ListReadIDs(reader.ID, ids)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
	got, err = repo.ListReadIDs("a\x00b", []string{"br_ann_1"})
	require.NoError(t, err)
	assert.Empty(t, got)

	_, err = NewAnnouncementRepository(canceledDB()).ListReadIDs(reader.ID, []string{"br_ann_1"})
	assert.Error(t, err)
}

func TestFlashRepository_FindByIDs(t *testing.T) {
	repo := NewFlashRepository(testDB)
	owner := insertTestUser(t, "br_fla_u1", "brflau1")
	t.Cleanup(func() { cleanupUser(t, owner.ID) })
	for _, id := range []string{"br_fla_1", "br_fla_2"} {
		cleanupFlash(t, id)
		require.NoError(t, repo.Create(newTestFlash(id, owner.ID, id)))
		t.Cleanup(func() { cleanupFlash(t, id) })
	}

	got, err := repo.FindByIDs([]string{"br_fla_2", "missing", "br_fla_1", "br_fla_1", "a\x00b"})
	require.NoError(t, err)
	require.Len(t, got, 2)
	for _, f := range got {
		one, err := repo.FindByID(f.ID)
		require.NoError(t, err)
		assert.Equal(t, one, f)
	}
	for _, ids := range [][]string{nil, {"a\x00b"}} {
		got, err = repo.FindByIDs(ids)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
	_, err = NewFlashRepository(canceledDB()).FindByIDs([]string{"br_fla_1"})
	assert.Error(t, err)
}

func TestGalleryRepository_ListLikedPostIDs(t *testing.T) {
	repo := NewGalleryRepository(testDB)
	liker, other := insertTestUser(t, "br_gal_u1", "brgalu1"), insertTestUser(t, "br_gal_u2", "brgalu2")
	t.Cleanup(func() { cleanupUser(t, liker.ID); cleanupUser(t, other.ID) })
	ids := []string{"br_gal_1", "br_gal_2", "br_gal_3"}
	for _, id := range ids {
		createRows(t, &model.GalleryPost{ID: id, UserID: other.ID, Title: "t", UpdatedAt: time.Now()})
	}
	createRows(t,
		&model.GalleryLike{ID: "br_gl_1", UserID: liker.ID, PostID: "br_gal_1"},
		&model.GalleryLike{ID: "br_gl_2", UserID: other.ID, PostID: "br_gal_2"},
		&model.GalleryLike{ID: "br_gl_3", UserID: liker.ID, PostID: "br_gal_3"},
	)

	got, err := repo.ListLikedPostIDs(liker.ID, []string{"br_gal_2", "br_gal_1", "br_gal_1", "missing", "a\x00b"})
	require.NoError(t, err)
	assert.Equal(t, []string{"br_gal_1"}, got, "渡したidのうち、本人がいいねしたものだけ")
	for _, id := range ids {
		one, err := repo.ExistsLike(liker.ID, id)
		require.NoError(t, err)
		got, err := repo.ListLikedPostIDs(liker.ID, []string{id})
		require.NoError(t, err)
		assert.Equal(t, one, len(got) == 1, id)
	}
	for _, in := range [][]string{nil, {"a\x00b"}} {
		got, err = repo.ListLikedPostIDs(liker.ID, in)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
	_, err = NewGalleryRepository(canceledDB()).ListLikedPostIDs(liker.ID, ids)
	assert.Error(t, err)
}

func TestClipRepositories_BatchReads(t *testing.T) {
	clips, notes, favs := NewClipRepository(testDB), NewClipNoteRepository(testDB), NewClipFavoriteRepository(testDB)
	owner, fan := insertTestUser(t, "br_clp_u1", "brclpu1"), insertTestUser(t, "br_clp_u2", "brclpu2")
	t.Cleanup(func() { cleanupUser(t, owner.ID); cleanupUser(t, fan.ID) })
	ids := []string{"br_clp_1", "br_clp_2", "br_clp_3"}
	for i, id := range ids {
		cleanupClip(t, id)
		c := newTestClip(id, owner.ID, id)
		c.IsPublic = i == 0
		createRows(t, c)
		t.Cleanup(func() { cleanupClip(t, id) })
	}
	text := "x"
	for _, id := range []string{"br_cln_1", "br_cln_2"} {
		createRows(t, &model.Note{ID: id, UserID: owner.ID, Text: &text, Visibility: model.NoteVisibilityPublic})
	}
	createRows(t,
		&model.ClipNote{ID: "br_cn_1", ClipID: ids[0], NoteID: "br_cln_1"},
		&model.ClipNote{ID: "br_cn_2", ClipID: ids[0], NoteID: "br_cln_2"},
		&model.ClipNote{ID: "br_cn_3", ClipID: ids[1], NoteID: "br_cln_1"},
		&model.ClipFavorite{ID: "br_cf_1", ClipID: ids[0], UserID: fan.ID},
		&model.ClipFavorite{ID: "br_cf_2", ClipID: ids[0], UserID: owner.ID},
		&model.ClipFavorite{ID: "br_cf_3", ClipID: ids[2], UserID: owner.ID},
	)
	query := []string{ids[1], ids[0], ids[0], ids[2], "missing", "a\x00b"}

	found, err := clips.FindByIDs(query)
	require.NoError(t, err)
	require.Len(t, found, 3, "非公開のものも返し、重複は1行にする")
	for _, c := range found {
		one, err := clips.FindByID(c.ID)
		require.NoError(t, err)
		assert.Equal(t, one, c)
	}
	noteCounts, err := notes.CountByClips(query)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{ids[0]: 2, ids[1]: 1}, noteCounts)
	favCounts, err := favs.CountByClips(query)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{ids[0]: 2, ids[2]: 1}, favCounts)
	for _, id := range ids {
		n, err := notes.CountByClip(id)
		require.NoError(t, err)
		assert.Equal(t, n, noteCounts[id])
		n, err = favs.CountByClip(id)
		require.NoError(t, err)
		assert.Equal(t, n, favCounts[id])
	}
	mine, err := favs.ListFavoritedClipIDs(fan.ID, query)
	require.NoError(t, err)
	assert.Equal(t, []string{ids[0]}, mine)

	for _, in := range [][]string{nil, {"a\x00b"}} {
		found, err = clips.FindByIDs(in)
		require.NoError(t, err)
		assert.Empty(t, found)
		noteCounts, err = notes.CountByClips(in)
		require.NoError(t, err)
		assert.Empty(t, noteCounts)
		mine, err = favs.ListFavoritedClipIDs(fan.ID, in)
		require.NoError(t, err)
		assert.Empty(t, mine)
	}

	down := canceledDB()
	_, err = NewClipRepository(down).FindByIDs(ids)
	assert.Error(t, err)
	_, err = NewClipNoteRepository(down).CountByClips(ids)
	assert.Error(t, err)
	_, err = NewClipFavoriteRepository(down).CountByClips(ids)
	assert.Error(t, err)
	_, err = NewClipFavoriteRepository(down).ListFavoritedClipIDs(fan.ID, ids)
	assert.Error(t, err)
}

func TestChatRepository_RoomStateBatchReads(t *testing.T) {
	repo := NewChatRepository(testDB)
	owner, viewer := insertTestUser(t, "br_cht_u1", "brchtu1"), insertTestUser(t, "br_cht_u2", "brchtu2")
	t.Cleanup(func() { cleanupUser(t, owner.ID); cleanupUser(t, viewer.ID) })
	ids := []string{"br_cht_1", "br_cht_2", "br_cht_3"}
	for _, id := range ids {
		createRows(t, &model.ChatRoom{ID: id, Name: id, OwnerID: owner.ID})
	}
	createRows(t,
		&model.ChatRoomMembership{ID: "br_cm_1", UserID: viewer.ID, RoomID: ids[0], IsMuted: true},
		&model.ChatRoomMembership{ID: "br_cm_2", UserID: viewer.ID, RoomID: ids[1]},
		&model.ChatRoomMembership{ID: "br_cm_3", UserID: owner.ID, RoomID: ids[2], IsMuted: true},
		&model.ChatRoomInvitation{ID: "br_ci_1", UserID: viewer.ID, RoomID: ids[2], Ignored: true},
		&model.ChatRoomInvitation{ID: "br_ci_2", UserID: owner.ID, RoomID: ids[0]},
	)
	query := []string{ids[2], ids[1], ids[0], ids[0], "missing", "a\x00b"}

	members, err := repo.ListMembershipsInRooms(viewer.ID, query)
	require.NoError(t, err)
	muted := map[string]bool{}
	for _, m := range members {
		one, err := repo.FindMembership(viewer.ID, m.RoomID)
		require.NoError(t, err)
		assert.Equal(t, one, m)
		muted[m.RoomID] = m.IsMuted
	}
	assert.Equal(t, map[string]bool{ids[0]: true, ids[1]: false}, muted)
	invited, err := repo.ListInvitedRoomIDs(viewer.ID, query)
	require.NoError(t, err)
	assert.Equal(t, []string{ids[2]}, invited, "無視した招待も、1件ずつの版と同じく数える")

	for _, in := range [][]string{nil, {"a\x00b"}} {
		members, err = repo.ListMembershipsInRooms(viewer.ID, in)
		require.NoError(t, err)
		assert.Empty(t, members)
		invited, err = repo.ListInvitedRoomIDs(viewer.ID, in)
		require.NoError(t, err)
		assert.Empty(t, invited)
	}
	down := NewChatRepository(canceledDB())
	_, err = down.ListMembershipsInRooms(viewer.ID, ids)
	assert.Error(t, err)
	_, err = down.ListInvitedRoomIDs(viewer.ID, ids)
	assert.Error(t, err)
}

func TestNoteRepository_ListReplyChainIDs(t *testing.T) {
	repo := NewNoteRepository(testDB)
	author := insertTestUser(t, "br_rch_u1", "brrchu1")
	t.Cleanup(func() { cleanupUser(t, author.ID) })
	text := "x"
	add := func(id string, replyTo *string) {
		createRows(t, &model.Note{ID: id, UserID: author.ID, Text: &text, Visibility: model.NoteVisibilityPublic, ReplyID: replyTo})
	}
	// idの順と返信の順を食い違わせる。
	chain := []string{"br_rch_c", "br_rch_a", "br_rch_d", "br_rch_b"}
	for i := len(chain) - 1; i >= 0; i-- {
		var parent *string
		if i+1 < len(chain) {
			parent = &chain[i+1]
		}
		add(chain[i], parent)
	}

	for limit, want := range map[int][]string{1: chain[:1], 3: chain[:3], 4: chain, math.MaxInt: chain} {
		got, err := repo.ListReplyChainIDs(chain[0], limit)
		require.NoError(t, err)
		assert.Equal(t, want, got, "limit=%d", limit)
	}
	got, err := repo.ListReplyChainIDs(chain[2], 10)
	require.NoError(t, err)
	assert.Equal(t, chain[2:], got, "途中からも始められる")

	// 返信先が輪になっていても止まり、同じidを2度返さない。
	require.NoError(t, testDB.Model(&model.Note{}).Where("id = ?", chain[3]).Update("replyId", chain[1]).Error)
	got, err = repo.ListReplyChainIDs(chain[0], math.MaxInt)
	require.NoError(t, err)
	assert.Equal(t, chain, got)

	for _, tc := range []struct {
		id    string
		limit int
	}{{"missing", 10}, {"", 10}, {"a\x00b", 10}, {chain[0], 0}} {
		got, err = repo.ListReplyChainIDs(tc.id, tc.limit)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
	_, err = NewNoteRepository(canceledDB()).ListReplyChainIDs(chain[0], 10)
	assert.Error(t, err)
}

func TestRoleAssignmentRepository_ListByUsers(t *testing.T) {
	repo := NewRoleAssignmentRepository(testDB)
	for _, uid := range []string{"br_ra_u1", "br_ra_u2", "br_ra_u3"} {
		u := insertTestUser(t, uid, uid[:5]+uid[6:])
		t.Cleanup(func() { cleanupUser(t, u.ID) })
	}
	now := time.Now()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for _, rid := range []string{"br_ra_r1", "br_ra_r2"} {
		require.NoError(t, NewRoleRepository(testDB).Create(&model.Role{
			ID: rid, UpdatedAt: now, LastUsedAt: now, Name: rid, Target: model.RoleTargetManual,
			Policies: datatypes.JSON("{}"), CondFormula: datatypes.JSON("{}"),
		}))
		t.Cleanup(func() { cleanupRole(t, rid) })
	}
	createRows(t,
		&model.RoleAssignment{ID: "br_ra_1", UserID: "br_ra_u1", RoleID: "br_ra_r1"},
		&model.RoleAssignment{ID: "br_ra_2", UserID: "br_ra_u1", RoleID: "br_ra_r2", ExpiresAt: &past},
		&model.RoleAssignment{ID: "br_ra_3", UserID: "br_ra_u2", RoleID: "br_ra_r1", ExpiresAt: &future},
		&model.RoleAssignment{ID: "br_ra_4", UserID: "br_ra_u2", RoleID: "br_ra_r2"},
		&model.RoleAssignment{ID: "br_ra_5", UserID: "br_ra_u3", RoleID: "br_ra_r1"},
	)
	idsOf := func(rows []*model.RoleAssignment) []string {
		out := []string{}
		for _, a := range rows {
			require.NotNil(t, a.Role)
			assert.Equal(t, a.RoleID, a.Role.ID)
			out = append(out, a.ID)
		}
		return out
	}

	rows, err := repo.ListByUsers([]string{"br_ra_u1", "br_ra_u2", "br_ra_u1", "missing", "a\x00b"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"br_ra_1", "br_ra_3", "br_ra_4"}, idsOf(rows), "期限切れとほかの利用者の行は返さない")
	var single []string
	for _, uid := range []string{"br_ra_u1", "br_ra_u2"} {
		one, err := repo.ListByUser(uid)
		require.NoError(t, err)
		single = append(single, idsOf(one)...)
	}
	assert.ElementsMatch(t, single, idsOf(rows), "1人ずつの版と同じ行")

	for _, ids := range [][]string{nil, {"a\x00b"}} {
		rows, err = repo.ListByUsers(ids)
		require.NoError(t, err)
		assert.Empty(t, rows)
	}
	_, err = NewRoleAssignmentRepository(canceledDB()).ListByUsers([]string{"br_ra_u1"})
	assert.Error(t, err)
}
