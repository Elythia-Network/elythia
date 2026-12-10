package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// markDeletedOnly marks the user as having deleted their account without the
// suspension flag. The account deletion sets both, but the listings must not
// depend on the suspension flag alone (#4385).
func markDeletedOnly(t *testing.T, userID string) {
	t.Helper()
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isDeleted" = true, "isSuspended" = false WHERE id = ?`, userID).Error)
}

// The timeline query hides notes written by, replying to, or renoting a local
// user who deleted their account, as it does for a suspended user. A deleted
// remote user is left alone: remote deletions do not keep the notes visible.
func TestNoteRepository_ListHomeTimeline_HidesDeletedLocalAuthor(t *testing.T) {
	repo := NewNoteRepository(testDB)
	viewer := insertTestUser(t, "u_del_v", "delviewer")
	normal := insertTestUser(t, "u_del_n", "delnormal")
	gone := insertTestUser(t, "u_del_g", "delgone")
	remote := insertTestUser(t, "u_del_r", "delremote")
	for _, id := range []string{viewer.ID, normal.ID, gone.ID, remote.ID} {
		defer cleanupUser(t, id)
	}
	markDeletedOnly(t, gone.ID)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isDeleted" = true, "host" = 'remote.example' WHERE id = ?`, remote.ID).Error)

	for i, fid := range []string{normal.ID, gone.ID, remote.ID} {
		flid := "flw_del_" + string(rune('a'+i))
		require.NoError(t, testDB.Exec(`INSERT INTO "following" (id, "followerId", "followeeId") VALUES (?, ?, ?)`, flid, viewer.ID, fid).Error)
		defer testDB.Exec(`DELETE FROM "following" WHERE id = ?`, flid)
	}

	txt := "hi"
	mkNote := func(n *model.Note) *model.Note {
		n.Text = &txt
		n.Visibility = model.NoteVisibilityPublic
		n.Reactions = datatypes.JSON([]byte("{}"))
		require.NoError(t, repo.Create(n))
		t.Cleanup(func() { cleanupNote(t, n.ID) })
		return n
	}
	plain := mkNote(&model.Note{ID: "n_del_plain", UserID: normal.ID})
	byGone := mkNote(&model.Note{ID: "n_del_own", UserID: gone.ID})
	replyToGone := mkNote(&model.Note{ID: "n_del_rep", UserID: normal.ID, ReplyID: &byGone.ID, ReplyUserID: &gone.ID})
	renoteOfGone := mkNote(&model.Note{ID: "n_del_rnt", UserID: normal.ID, RenoteID: &byGone.ID, RenoteUserID: &gone.ID})
	byRemote := mkNote(&model.Note{ID: "n_del_remote", UserID: remote.ID})

	rows, err := repo.ListHomeTimeline(viewer.ID, 50, "", "", model.TimelineDBFilter{ViewerID: viewer.ID})
	require.NoError(t, err)
	ids := map[string]bool{}
	for _, n := range rows {
		ids[n.ID] = true
	}
	assert.True(t, ids[plain.ID], "an active author's note is listed")
	assert.False(t, ids[byGone.ID], "a deleted local author's note is hidden")
	assert.False(t, ids[replyToGone.ID], "a reply to a deleted local author is hidden")
	assert.False(t, ids[renoteOfGone.ID], "a renote of a deleted local author is hidden")
	assert.True(t, ids[byRemote.ID], "a deleted remote user's note is not affected by this rule")
}

func TestNoteRepository_ListFeaturedByUser_HidesDeletedLocalAuthor(t *testing.T) {
	repo := NewNoteRepository(testDB)
	author := insertTestUser(t, "feat_del_u", "featdelu")
	defer cleanupUser(t, author.ID)

	note := &model.Note{ID: "feat_del_n1", UserID: author.ID, Visibility: "public", RenoteCount: 5}
	require.NoError(t, testDB.Create(note).Error)
	defer testDB.Exec(`DELETE FROM "note" WHERE id = ?`, note.ID)

	got, err := repo.ListFeaturedByUser(author.ID, "", "", 10)
	require.NoError(t, err)
	require.Len(t, got, 1, "listed before the deletion")

	markDeletedOnly(t, author.ID)
	got, err = repo.ListFeaturedByUser(author.ID, "", "", 10)
	require.NoError(t, err)
	require.Empty(t, got, "hidden after the deletion")
}

// users/notes keeps the owner's own notes (the handler decides on the owner),
// but drops replies to and renotes of a third party who deleted their account.
func TestNoteRepository_ListByUserIDFiltered_HidesDeletedLocalEmbedAuthor(t *testing.T) {
	repo := NewNoteRepository(testDB)
	owner := insertTestUser(t, "u_undel_o", "undelowner")
	gone := insertTestUser(t, "u_undel_g", "undelgone")
	defer cleanupUser(t, owner.ID)
	defer cleanupUser(t, gone.ID)
	markDeletedOnly(t, gone.ID)

	txt := "hi"
	mkNote := func(n *model.Note) *model.Note {
		n.Text = &txt
		n.Visibility = model.NoteVisibilityPublic
		n.Reactions = datatypes.JSON([]byte("{}"))
		require.NoError(t, repo.Create(n))
		t.Cleanup(func() { cleanupNote(t, n.ID) })
		return n
	}
	goneNote := mkNote(&model.Note{ID: "n_undel_gone", UserID: gone.ID})
	own := mkNote(&model.Note{ID: "n_undel_own", UserID: owner.ID})
	renoteOfGone := mkNote(&model.Note{ID: "n_undel_rnt", UserID: owner.ID, RenoteID: &goneNote.ID, RenoteUserID: &gone.ID})

	rows, err := repo.ListByUserIDFiltered(owner.ID, "", "", "", 50, false, true, true, false)
	require.NoError(t, err)
	ids := map[string]bool{}
	for _, n := range rows {
		ids[n.ID] = true
	}
	assert.True(t, ids[own.ID])
	assert.False(t, ids[renoteOfGone.ID], "a renote of a deleted local author is hidden")
}

func TestNoteReactionRepository_ListByUserID_HidesDeletedLocalNoteAuthor(t *testing.T) {
	repo := NewNoteReactionRepository(testDB)
	author := insertTestUser(t, "u_nr_del_a", "rxdela")
	reactor := insertTestUser(t, "u_nr_del_r", "rxdelr")
	defer cleanupUser(t, author.ID)
	defer cleanupUser(t, reactor.ID)

	noteRepo := NewNoteRepository(testDB)
	note := &model.Note{ID: "n_nr_del", UserID: author.ID, Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}"))}
	require.NoError(t, noteRepo.Create(note))
	defer cleanupNote(t, note.ID)
	rec := &model.NoteReaction{ID: "rx_del_1", UserID: reactor.ID, NoteID: note.ID, Reaction: "👍"}
	require.NoError(t, repo.Create(rec))
	defer cleanupReaction(t, rec.ID)

	out, err := repo.ListByUserID(reactor.ID, "", "", "", 10)
	require.NoError(t, err)
	require.Len(t, out, 1, "listed before the deletion")

	markDeletedOnly(t, author.ID)
	out, err = repo.ListByUserID(reactor.ID, "", "", "", 10)
	require.NoError(t, err)
	require.Empty(t, out, "a reaction to a deleted local author's note is hidden")
}

// mkDeletedAuthorNote inserts a public note for the deleted-author tests.
func mkDeletedAuthorNote(t *testing.T, n *model.Note) *model.Note {
	t.Helper()
	txt := "hi"
	n.Text = &txt
	n.Visibility = model.NoteVisibilityPublic
	n.Reactions = datatypes.JSON([]byte("{}"))
	require.NoError(t, NewNoteRepository(testDB).Create(n))
	t.Cleanup(func() { cleanupNote(t, n.ID) })
	return n
}

// notes/reactions drops a deleted local reactor before LIMIT, so the page stays
// full. A deleted remote reactor is not affected.
func TestNoteReactionRepository_ListByNoteID_HidesDeletedLocalReactor(t *testing.T) {
	repo := NewNoteReactionRepository(testDB)
	author := insertTestUser(t, "u_rxn_a", "rxna")
	alive := insertTestUser(t, "u_rxn_l", "rxnl")
	gone := insertTestUser(t, "u_rxn_g", "rxng")
	remote := insertTestUser(t, "u_rxn_r", "rxnr")
	for _, id := range []string{author.ID, alive.ID, gone.ID, remote.ID} {
		defer cleanupUser(t, id)
	}
	markDeletedOnly(t, gone.ID)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isDeleted" = true, "host" = 'remote.example' WHERE id = ?`, remote.ID).Error)
	note := mkDeletedAuthorNote(t, &model.Note{ID: "n_rxn", UserID: author.ID})
	// id の大小で新しい順が決まる。退会した利用者のリアクションを最新にして、
	// LIMIT の後で除くとページが欠ける形にする。
	for _, rx := range []*model.NoteReaction{
		{ID: "rxn_1", UserID: alive.ID, NoteID: note.ID, Reaction: "👍"},
		{ID: "rxn_2", UserID: remote.ID, NoteID: note.ID, Reaction: "👍"},
		{ID: "rxn_3", UserID: gone.ID, NoteID: note.ID, Reaction: "👍"},
	} {
		require.NoError(t, repo.Create(rx))
		defer cleanupReaction(t, rx.ID)
	}

	got, err := repo.ListByNoteID(note.ID, "", "", 2, nil)
	require.NoError(t, err)
	ids := make([]string, 0, len(got))
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	assert.Equal(t, []string{"rxn_2", "rxn_1"}, ids, "the deleted local reactor is skipped before LIMIT")
}

// i/favorites skips favorites of a note written by, or renoting, a local user
// who deleted their account, before LIMIT.
func TestNoteFavoriteRepository_ListByUser_HidesDeletedLocalAuthor(t *testing.T) {
	repo := NewNoteFavoriteRepository(testDB)
	viewer := insertTestUser(t, "u_fav_v", "favv")
	alive := insertTestUser(t, "u_fav_l", "favl")
	gone := insertTestUser(t, "u_fav_g", "favg")
	for _, id := range []string{viewer.ID, alive.ID, gone.ID} {
		defer cleanupUser(t, id)
	}
	plain := mkDeletedAuthorNote(t, &model.Note{ID: "n_fav_plain", UserID: alive.ID})
	byGone := mkDeletedAuthorNote(t, &model.Note{ID: "n_fav_gone", UserID: gone.ID})
	renoteOfGone := mkDeletedAuthorNote(t, &model.Note{ID: "n_fav_rnt", UserID: alive.ID, RenoteID: &byGone.ID, RenoteUserID: &gone.ID})
	for i, nid := range []string{plain.ID, renoteOfGone.ID, byGone.ID} {
		f := &model.NoteFavorite{ID: "fav_del_" + string(rune('1'+i)), UserID: viewer.ID, NoteID: nid}
		require.NoError(t, repo.Create(f))
		defer testDB.Exec(`DELETE FROM "note_favorite" WHERE id = ?`, f.ID)
	}

	got, err := repo.ListByUser(viewer.ID, "", "", 10)
	require.NoError(t, err)
	require.Len(t, got, 3, "listed before the deletion")

	markDeletedOnly(t, gone.ID)
	got, err = repo.ListByUser(viewer.ID, "", "", 1)
	require.NoError(t, err)
	require.Len(t, got, 1, "the page stays full")
	assert.Equal(t, plain.ID, got[0].NoteID)
}

// clips/notes skips a deleted local author's note before LIMIT.
func TestClipNoteRepository_ListByClipVisible_HidesDeletedLocalAuthor(t *testing.T) {
	repo := NewClipNoteRepository(testDB)
	owner := insertTestUser(t, "u_clp_o", "clpo")
	gone := insertTestUser(t, "u_clp_g", "clpg")
	for _, id := range []string{owner.ID, gone.ID} {
		defer cleanupUser(t, id)
	}
	clip := &model.Clip{ID: "clp_del", UserID: owner.ID, Name: "c", IsPublic: true}
	require.NoError(t, testDB.Create(clip).Error)
	defer testDB.Exec(`DELETE FROM "clip" WHERE id = ?`, clip.ID)
	plain := mkDeletedAuthorNote(t, &model.Note{ID: "n_clp_1", UserID: owner.ID})
	byGone := mkDeletedAuthorNote(t, &model.Note{ID: "n_clp_2", UserID: gone.ID})
	for i, nid := range []string{plain.ID, byGone.ID} {
		cn := &model.ClipNote{ID: "cn_del_" + string(rune('1'+i)), ClipID: clip.ID, NoteID: nid}
		require.NoError(t, repo.Create(cn))
	}
	markDeletedOnly(t, gone.ID)

	got, err := repo.ListByClipVisible(clip.ID, owner.ID, "", "", 1, nil)
	require.NoError(t, err)
	require.Len(t, got, 1, "the page stays full")
	assert.Equal(t, plain.ID, got[0].NoteID)
}

// A quote of a deleted local author's note, reached through a renote, comes
// back without the deleted note embedded (depth 2). The ID stays so clients
// render it as a deleted note. A deleted remote author's note stays embedded.
func TestNoteRepository_Hydrate_DropsDeletedLocalAuthorAtDepthTwo(t *testing.T) {
	repo := NewNoteRepository(testDB)
	alive := insertTestUser(t, "u_d2_l", "d2l")
	gone := insertTestUser(t, "u_d2_g", "d2g")
	remote := insertTestUser(t, "u_d2_r", "d2r")
	for _, id := range []string{alive.ID, gone.ID, remote.ID} {
		defer cleanupUser(t, id)
	}
	byGone := mkDeletedAuthorNote(t, &model.Note{ID: "n_d2_gone", UserID: gone.ID})
	replied := mkDeletedAuthorNote(t, &model.Note{ID: "n_d2_rep", UserID: gone.ID})
	byRemote := mkDeletedAuthorNote(t, &model.Note{ID: "n_d2_remote", UserID: remote.ID})
	txt := "quote"
	quote := &model.Note{ID: "n_d2_q", UserID: alive.ID, Text: &txt, RenoteID: &byGone.ID, RenoteUserID: &gone.ID, ReplyID: &replied.ID, ReplyUserID: &gone.ID}
	mkDeletedAuthorNote(t, quote)
	quoteRemote := &model.Note{ID: "n_d2_qr", UserID: alive.ID, Text: &txt, RenoteID: &byRemote.ID, RenoteUserID: &remote.ID}
	mkDeletedAuthorNote(t, quoteRemote)
	renote := mkDeletedAuthorNote(t, &model.Note{ID: "n_d2_r", UserID: alive.ID, RenoteID: &quote.ID, RenoteUserID: &alive.ID})
	renoteRemote := mkDeletedAuthorNote(t, &model.Note{ID: "n_d2_rr", UserID: alive.ID, RenoteID: &quoteRemote.ID, RenoteUserID: &alive.ID})

	got, err := repo.FindByIDWithRelations(renote.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Renote)
	require.NotNil(t, got.Renote.Renote, "embedded before the deletion")
	require.NotNil(t, got.Renote.Reply, "embedded before the deletion")

	markDeletedOnly(t, gone.ID)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isDeleted" = true, "host" = 'remote.example' WHERE id = ?`, remote.ID).Error)
	got, err = repo.FindByIDWithRelations(renote.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Renote)
	assert.Nil(t, got.Renote.Renote, "the quoted note of a deleted local author is dropped")
	assert.Nil(t, got.Renote.Reply, "the reply target of a deleted local author is dropped")
	require.NotNil(t, got.Renote.RenoteID)
	assert.Equal(t, byGone.ID, *got.Renote.RenoteID)

	got, err = repo.FindByIDWithRelations(renoteRemote.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Renote)
	assert.NotNil(t, got.Renote.Renote, "a deleted remote author's note is not affected")
}

// notes/polls/recommendation skips a poll kept after its local author deleted
// their account (#4385). Upstream keeps suspended authors' polls, so only the
// deletion is excluded.
func TestPollRepository_ListRecommendation_HidesDeletedLocalAuthor(t *testing.T) {
	repo := NewPollRepository(testDB)
	viewer := insertTestUser(t, "u_lrd_v", "lrdv")
	gone := insertTestUser(t, "u_lrd_g", "lrdg")
	suspended := insertTestUser(t, "u_lrd_s", "lrds")
	for _, id := range []string{viewer.ID, gone.ID, suspended.ID} {
		defer cleanupUser(t, id)
	}
	for _, p := range []struct{ id, userID string }{{"p_lrd_gone", gone.ID}, {"p_lrd_susp", suspended.ID}} {
		mkDeletedAuthorNote(t, &model.Note{ID: p.id, UserID: p.userID, HasPoll: true})
		require.NoError(t, repo.Create(&model.Poll{
			NoteID: p.id, Choices: model.StringArray{"a"}, Votes: model.Int64Array{0},
			NoteVisibility: model.NoteVisibilityPublic, UserID: p.userID,
		}))
	}
	markDeletedOnly(t, gone.ID)
	require.NoError(t, testDB.Exec(`UPDATE "user" SET "isSuspended" = true WHERE id = ?`, suspended.ID).Error)

	ids, err := repo.ListRecommendation(viewer.ID, nil, true, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"p_lrd_susp"}, ids)
}

// i/page-likes and i/gallery/likes skip likes of a deleted local author's page
// or post before LIMIT, so the page stays full (#4385).
func TestLikeRepositories_ListByUser_HideDeletedLocalAuthor(t *testing.T) {
	viewer := insertTestUser(t, "u_lk_v", "lkv")
	alive := insertTestUser(t, "u_lk_l", "lkl")
	gone := insertTestUser(t, "u_lk_g", "lkg")
	for _, id := range []string{viewer.ID, alive.ID, gone.ID} {
		defer cleanupUser(t, id)
	}
	for _, p := range []*model.Page{
		{ID: "pg_lk_a", UserID: alive.ID, Name: "a", Title: "a", Visibility: model.PageVisibilityPublic},
		{ID: "pg_lk_g", UserID: gone.ID, Name: "g", Title: "g", Visibility: model.PageVisibilityPublic},
	} {
		p.Content = datatypes.JSON([]byte("[]"))
		p.Variables = datatypes.JSON([]byte("[]"))
		require.NoError(t, testDB.Create(p).Error)
		defer testDB.Exec(`DELETE FROM "page" WHERE id = ?`, p.ID)
	}
	for _, g := range []*model.GalleryPost{
		{ID: "gp_lk_a", UserID: alive.ID, Title: "a", FileIDs: []string{}, Tags: []string{}},
		{ID: "gp_lk_g", UserID: gone.ID, Title: "g", FileIDs: []string{}, Tags: []string{}},
	} {
		require.NoError(t, testDB.Create(g).Error)
		defer testDB.Exec(`DELETE FROM "gallery_post" WHERE id = ?`, g.ID)
	}
	// id の大小で新しい順が決まる。退会した利用者の分を最新にする。
	require.NoError(t, testDB.Create(&model.PageLike{ID: "pl_lk_1", UserID: viewer.ID, PageID: "pg_lk_a"}).Error)
	require.NoError(t, testDB.Create(&model.PageLike{ID: "pl_lk_2", UserID: viewer.ID, PageID: "pg_lk_g"}).Error)
	require.NoError(t, testDB.Create(&model.GalleryLike{ID: "gl_lk_1", UserID: viewer.ID, PostID: "gp_lk_a"}).Error)
	require.NoError(t, testDB.Create(&model.GalleryLike{ID: "gl_lk_2", UserID: viewer.ID, PostID: "gp_lk_g"}).Error)
	markDeletedOnly(t, gone.ID)

	pl, err := NewPageLikeRepository(testDB).ListByUser(viewer.ID, "", "", 1, 0)
	require.NoError(t, err)
	require.Len(t, pl, 1, "the page stays full")
	assert.Equal(t, "pl_lk_1", pl[0].ID)

	gl, err := NewGalleryRepository(testDB).ListLikesByUser(viewer.ID, "", "", 1, 0)
	require.NoError(t, err)
	require.Len(t, gl, 1, "the page stays full")
	assert.Equal(t, "gl_lk_1", gl[0].ID)
}
