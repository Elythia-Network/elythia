package repository

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

func TestReversiRepository_DeleteOutdatedGames(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revd_1", "reversidel1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revd_2", "reversidel2")
	defer cleanupUser(t, u2.ID)

	mk := func(id string, started bool) *model.ReversiGame {
		return &model.ReversiGame{
			ID: id, User1ID: u1.ID, User2ID: u2.ID, IsStarted: started,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
		}
	}
	// id は時刻順ソート可能 (aidx)。"a..." < "z..." を閾値として使う。
	require.NoError(t, repo.Create(mk("aaa_old_unstarted", false))) // outdated (id < threshold, 未開始)
	require.NoError(t, repo.Create(mk("aaa_old_started", true)))    // 開始済みは消さない
	require.NoError(t, repo.Create(mk("zzz_new_unstarted", false))) // id >= threshold は消さない
	defer testDB.Exec(`DELETE FROM "reversi_game" WHERE id IN (?,?,?)`, "aaa_old_unstarted", "aaa_old_started", "zzz_new_unstarted")

	n, err := repo.DeleteOutdatedGames("bbb_threshold")
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "id < threshold かつ未開始のみ削除")
	_, err = repo.FindByID("aaa_old_unstarted")
	assert.Error(t, err, "outdated は削除済み")
	_, err = repo.FindByID("aaa_old_started")
	assert.NoError(t, err, "開始済みは残る")
	_, err = repo.FindByID("zzz_new_unstarted")
	assert.NoError(t, err, "新しい game は残る")
}

// TestReversiRepository_ListOutdatedFederatedGames checks that the clean cron
// only gets the outdated not-started games with a remote player, oldest first
// and bounded by limit (#3956).
func TestReversiRepository_ListOutdatedFederatedGames(t *testing.T) {
	repo := NewReversiRepository(testDB)
	local1 := insertTestUser(t, "u_revf_l1", "reversifed1")
	defer cleanupUser(t, local1.ID)
	local2 := insertTestUser(t, "u_revf_l2", "reversifed2")
	defer cleanupUser(t, local2.ID)
	remote := insertRemoteTestUser(t, "u_revf_r1", "reversifedr", "remote.example")
	defer cleanupUser(t, remote.ID)

	mk := func(id, u1, u2 string, started bool) *model.ReversiGame {
		return &model.ReversiGame{
			ID: id, User1ID: u1, User2ID: u2, IsStarted: started,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
		}
	}
	ids := []string{"aaa_fed_invite", "aab_fed_invitee", "aac_fed_started", "aad_local", "zzz_fed_new"}
	defer testDB.Exec(`DELETE FROM "reversi_game" WHERE id IN ?`, ids)
	require.NoError(t, repo.Create(mk("aaa_fed_invite", local1.ID, remote.ID, false)))  // 招待した側がローカル
	require.NoError(t, repo.Create(mk("aab_fed_invitee", remote.ID, local1.ID, false))) // 招待された側がローカル
	require.NoError(t, repo.Create(mk("aac_fed_started", local1.ID, remote.ID, true)))  // 開始済み
	require.NoError(t, repo.Create(mk("aad_local", local1.ID, local2.ID, false)))       // ローカル同士
	require.NoError(t, repo.Create(mk("zzz_fed_new", local1.ID, remote.ID, false)))     // 閾値より新しい

	games, err := repo.ListOutdatedFederatedGames("bbb_threshold", 100)
	require.NoError(t, err)
	got := make([]string, 0, len(games))
	for _, g := range games {
		got = append(got, g.ID)
		require.NotNil(t, g.User1, "User1 is preloaded")
		require.NotNil(t, g.User2, "User2 is preloaded")
	}
	assert.Equal(t, []string{"aaa_fed_invite", "aab_fed_invitee"}, got)

	games, err = repo.ListOutdatedFederatedGames("bbb_threshold", 1)
	require.NoError(t, err)
	require.Len(t, games, 1)
	assert.Equal(t, "aaa_fed_invite", games[0].ID, "oldest first under the limit")

	games, err = repo.ListOutdatedFederatedGames("bbb_threshold", 0)
	require.NoError(t, err)
	assert.Len(t, games, 2, "limit <= 0 falls back to the default")
}

// TestReversiRepository_DeleteNotStarted checks that the clean cron never
// removes a game that started after it was listed (#3956).
func TestReversiRepository_DeleteNotStarted(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revn_1", "reversins1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revn_2", "reversins2")
	defer cleanupUser(t, u2.ID)
	mk := func(id string, started bool) *model.ReversiGame {
		return &model.ReversiGame{
			ID: id, User1ID: u1.ID, User2ID: u2.ID, IsStarted: started,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
		}
	}
	require.NoError(t, repo.Create(mk("rev_dns_pending", false)))
	require.NoError(t, repo.Create(mk("rev_dns_started", true)))
	defer testDB.Exec(`DELETE FROM "reversi_game" WHERE id IN (?,?)`, "rev_dns_pending", "rev_dns_started")

	ok, err := repo.DeleteNotStarted("rev_dns_started")
	require.NoError(t, err)
	assert.False(t, ok)
	_, err = repo.FindByID("rev_dns_started")
	require.NoError(t, err, "a started game is kept")

	ok, err = repo.DeleteNotStarted("rev_dns_pending")
	require.NoError(t, err)
	assert.True(t, ok)
	_, err = repo.FindByID("rev_dns_pending")
	require.Error(t, err)

	ok, err = repo.DeleteNotStarted("rev_dns_pending")
	require.NoError(t, err)
	assert.False(t, ok, "an already removed game reports false")
}

// TestReversiRepository_UpdateReadyState_Guards verifies the atomic ready
// update and its pre-start guard semantics (#1626).
func TestReversiRepository_UpdateReadyState_Guards(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revg_1", "reversigrd1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revg_2", "reversigrd2")
	defer cleanupUser(t, u2.ID)

	game := &model.ReversiGame{
		ID: "rev_grd_1", User1ID: u1.ID, User2ID: u2.ID,
		Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
	}
	require.NoError(t, repo.Create(game))
	defer testDB.Exec(`DELETE FROM "reversi_game" WHERE id = ?`, game.ID)

	// 正常系: 自分のカラムだけ更新され、最新行が返る
	got, err := repo.UpdateReadyState(game.ID, true, true)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.True(t, got.User1Ready)
	assert.False(t, got.User2Ready)

	got, err = repo.UpdateReadyState(game.ID, false, true)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.True(t, got.User1Ready, "user2側の更新でuser1Readyが失われてはならない")
	assert.True(t, got.User2Ready)

	// started後のready変更はguardで無視され(nil, nil)が返る
	require.NoError(t, testDB.Exec(`UPDATE "reversi_game" SET "isStarted" = true WHERE id = ?`, game.ID).Error)
	got, err = repo.UpdateReadyState(game.ID, true, false)
	require.NoError(t, err)
	assert.Nil(t, got, "started後のready変更はguardで弾かれる")

	// 存在しない行も(nil, nil)
	got, err = repo.UpdateReadyState("rev_grd_ghost", true, true)
	require.NoError(t, err)
	assert.Nil(t, got)
}

// TestReversiRepository_UpdateSetting checks that a setting change writes only
// its own column and the ready flags, and never touches a started, ended or
// removed game (#4576).
func TestReversiRepository_UpdateSetting(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revset_1", "reversiset1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revset_2", "reversiset2")
	defer cleanupUser(t, u2.ID)

	const gameID = "rev_set_1"
	reset := func(t *testing.T) {
		t.Helper()
		require.NoError(t, repo.Delete(gameID))
		require.NoError(t, repo.Create(&model.ReversiGame{
			ID: gameID, User1ID: u1.ID, User2ID: u2.ID, User1Ready: true, User2Ready: true,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
		}))
	}
	defer func() { _ = repo.Delete(gameID) }()

	// 渡す対局はすべての設定が変わっている。keyの列だけが書かれることを見る。
	changed := &model.ReversiGame{
		ID: gameID, Map: model.StringArray{"-b-", "-w-"}, BW: "2", TimeLimitForEachTurn: 30,
		IsLlotheo: true, CanPutEverywhere: true, LoopedBoard: true, NoIrregularRules: true,
		IsEnded: true,
	}
	settings := map[string]func(*model.ReversiGame) any{
		"map":                  func(g *model.ReversiGame) any { return g.Map },
		"bw":                   func(g *model.ReversiGame) any { return g.BW },
		"timeLimitForEachTurn": func(g *model.ReversiGame) any { return g.TimeLimitForEachTurn },
		"isLlotheo":            func(g *model.ReversiGame) any { return g.IsLlotheo },
		"canPutEverywhere":     func(g *model.ReversiGame) any { return g.CanPutEverywhere },
		"loopedBoard":          func(g *model.ReversiGame) any { return g.LoopedBoard },
		"noIrregularRules":     func(g *model.ReversiGame) any { return g.NoIrregularRules },
	}
	for key := range settings {
		t.Run(key, func(t *testing.T) {
			reset(t)
			before, err := repo.FindByID(gameID)
			require.NoError(t, err)
			ok, err := repo.UpdateSetting(changed, key)
			require.NoError(t, err)
			require.True(t, ok)
			got, err := repo.FindByID(gameID)
			require.NoError(t, err)
			for name, value := range settings {
				want := before
				if name == key {
					want = changed
				}
				assert.Equal(t, value(want), value(got), name)
			}
			assert.False(t, got.User1Ready)
			assert.False(t, got.User2Ready)
			assert.False(t, got.IsEnded)
		})
	}

	for _, column := range []string{"isStarted", "isEnded"} {
		t.Run("guard "+column, func(t *testing.T) {
			reset(t)
			require.NoError(t, testDB.Exec(`UPDATE "reversi_game" SET "`+column+`" = true WHERE id = ?`, gameID).Error)
			ok, err := repo.UpdateSetting(changed, "bw")
			require.NoError(t, err)
			assert.False(t, ok)
			got, err := repo.FindByID(gameID)
			require.NoError(t, err)
			assert.Equal(t, "random", got.BW)
			assert.True(t, got.User1Ready)
			assert.Equal(t, column == "isStarted", got.IsStarted)
		})
	}

	t.Run("removed game is not recreated", func(t *testing.T) {
		require.NoError(t, repo.Delete(gameID))
		ok, err := repo.UpdateSetting(changed, "bw")
		require.NoError(t, err)
		assert.False(t, ok)
		_, err = repo.FindByID(gameID)
		assert.True(t, IsNotFound(err))
	})

	t.Run("unknown key", func(t *testing.T) {
		_, err := repo.UpdateSetting(changed, "winnerId")
		assert.Error(t, err)
	})
}

// TestReversiRepository_UpdateReadyState_ConcurrentNoLostUpdate is the
// regression test for #1626: concurrent per-player ready updates must not
// clobber each other. full-row Saveに退行するとここが高確率で落ちる。
func TestReversiRepository_UpdateReadyState_ConcurrentNoLostUpdate(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revc_1", "reversicon1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revc_2", "reversicon2")
	defer cleanupUser(t, u2.ID)

	for i := 0; i < 20; i++ {
		gameID := fmt.Sprintf("rev_con_%02d", i)
		game := &model.ReversiGame{
			ID: gameID, User1ID: u1.ID, User2ID: u2.ID,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
		}
		require.NoError(t, repo.Create(game))

		var wg sync.WaitGroup
		wg.Add(2)
		errs := make([]error, 2)
		go func() {
			defer wg.Done()
			_, errs[0] = repo.UpdateReadyState(gameID, true, true)
		}()
		go func() {
			defer wg.Done()
			_, errs[1] = repo.UpdateReadyState(gameID, false, true)
		}()
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])

		got, err := repo.FindByID(gameID)
		require.NoError(t, err)
		assert.True(t, got.User1Ready, "iteration %d: user1Ready must survive concurrent update", i)
		assert.True(t, got.User2Ready, "iteration %d: user2Ready must survive concurrent update", i)
		require.NoError(t, repo.Delete(gameID))
	}
}

// TestReversiRepository_MarkStarted_RequiresBothReady checks that a game whose
// ready flags were cleared by a setting change is not started (#4576).
func TestReversiRepository_MarkStarted_RequiresBothReady(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revmr_1", "reversimr1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revmr_2", "reversimr2")
	defer cleanupUser(t, u2.ID)

	const gameID = "rev_mrr_1"
	require.NoError(t, repo.Create(&model.ReversiGame{
		ID: gameID, User1ID: u1.ID, User2ID: u2.ID, User1Ready: true, User2Ready: true,
		Map: model.StringArray{"--------"}, BW: "1", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
	}))
	defer func() { _ = repo.Delete(gameID) }()

	black := 1
	now := time.Now()
	claim := &model.ReversiGame{ID: gameID, BW: "2", Black: &black, StartedAt: &now}
	changed, err := repo.UpdateSetting(claim, "bw")
	require.NoError(t, err)
	require.True(t, changed)

	for _, tc := range []struct{ user1, user2, want bool }{
		{false, false, false},
		{true, false, false},
		{false, true, false},
		{true, true, true},
	} {
		for user1, ready := range map[bool]bool{true: tc.user1, false: tc.user2} {
			_, err := repo.UpdateReadyState(gameID, user1, ready)
			require.NoError(t, err)
		}
		ok, err := repo.MarkStarted(claim)
		require.NoError(t, err)
		assert.Equal(t, tc.want, ok, "ready = %v, %v", tc.user1, tc.user2)
		got, err := repo.FindByID(gameID)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got.IsStarted)
	}
}

// TestReversiRepository_MarkStarted_SingleWinner verifies the started claim is
// won by exactly one concurrent caller (#1626).
func TestReversiRepository_MarkStarted_SingleWinner(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_revm_1", "reversimrk1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_revm_2", "reversimrk2")
	defer cleanupUser(t, u2.ID)

	for i := 0; i < 10; i++ {
		gameID := fmt.Sprintf("rev_mrk_%02d", i)
		game := &model.ReversiGame{
			ID: gameID, User1ID: u1.ID, User2ID: u2.ID, User1Ready: true, User2Ready: true,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90, Logs: datatypes.JSON("[]"),
		}
		require.NoError(t, repo.Create(game))

		black := 1
		now := time.Now()
		crc := "12345"
		claim := &model.ReversiGame{ID: gameID, Black: &black, StartedAt: &now, CRC32: &crc}

		var wg sync.WaitGroup
		wg.Add(2)
		wins := make([]bool, 2)
		errs := make([]error, 2)
		for j := 0; j < 2; j++ {
			go func(j int) {
				defer wg.Done()
				wins[j], errs[j] = repo.MarkStarted(claim)
			}(j)
		}
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		winners := 0
		for _, w := range wins {
			if w {
				winners++
			}
		}
		assert.Equal(t, 1, winners, "iteration %d: exactly one caller must win the start claim", i)

		got, err := repo.FindByID(gameID)
		require.NoError(t, err)
		assert.True(t, got.IsStarted)
		require.NotNil(t, got.Black)
		assert.Equal(t, 1, *got.Black)
		require.NotNil(t, got.CRC32)
		assert.Equal(t, "12345", *got.CRC32)
		assert.NotNil(t, got.StartedAt)
		require.NoError(t, repo.Delete(gameID))
	}
}

func TestReversiRepository_CRUD(t *testing.T) {
	repo := NewReversiRepository(testDB)
	u1 := insertTestUser(t, "u_rev_1", "reversiuser1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_rev_2", "reversiuser2")
	defer cleanupUser(t, u2.ID)

	game := &model.ReversiGame{
		ID:                   "rev_g1",
		User1ID:              u1.ID,
		User2ID:              u2.ID,
		Map:                  model.StringArray{"--------", "--------", "--------", "---wb---", "---bw---", "--------", "--------", "--------"},
		BW:                   "random",
		TimeLimitForEachTurn: 90,
		Logs:                 datatypes.JSON("[]"),
	}
	require.NoError(t, repo.Create(game))
	defer testDB.Exec(`DELETE FROM "reversi_game" WHERE id = ?`, game.ID)

	// FindByID
	got, err := repo.FindByID(game.ID)
	require.NoError(t, err)
	assert.Equal(t, u1.ID, got.User1ID)

	// FindByID not found
	_, err = repo.FindByID("ghost")
	assert.Error(t, err)

	// Update + ListByUser
	got.BW = "1"
	require.NoError(t, repo.Update(got))
	list, err := repo.ListByUser(u1.ID, 10)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(list), 1)

	// ListActive
	active, err := repo.ListActive()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(active), 1)

	// Delete
	require.NoError(t, repo.Delete(game.ID))
	_, err = repo.FindByID(game.ID)
	assert.Error(t, err)
}

// **招待の重複排除を一覧の窓で代用しない。** 以前は `ListByUser(invitee, 20)`
// の中を線形に探していたので、**別の相手からの招待を 20 件流し込むだけで
// 重複排除が破れ**、同じ相手からの再送が新しい行を作れるようになっていた
// (1 ペアあたりの上限が消える)。条件を SQL に渡せば窓に依存しない。
func TestReversiRepository_FindPendingInvitation(t *testing.T) {
	repo := NewReversiRepository(testDB)
	invitee := insertTestUser(t, "u_revfpi_0", "revfpi0")
	defer cleanupUser(t, invitee.ID)
	inviter := insertTestUser(t, "u_revfpi_1", "revfpi1")
	defer cleanupUser(t, inviter.ID)

	var ids []string
	mk := func(id, u1, u2 string, started, ended bool) {
		g := &model.ReversiGame{
			ID: id, User1ID: u1, User2ID: u2, IsStarted: started, IsEnded: ended,
			Map: model.StringArray{"--------"}, BW: "random", TimeLimitForEachTurn: 90,
			Logs: datatypes.JSON("[]"),
		}
		require.NoError(t, repo.Create(g))
		ids = append(ids, id)
	}
	defer func() {
		for _, id := range ids {
			testDB.Exec(`DELETE FROM "reversi_game" WHERE id = ?`, id)
		}
	}()

	t.Run("招待が無ければ nil", func(t *testing.T) {
		got, err := repo.FindPendingInvitation(invitee.ID, inviter.ID)
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	mk("revfpi_a_pending", inviter.ID, invitee.ID, false, false)

	t.Run("pending な招待を返す", func(t *testing.T) {
		got, err := repo.FindPendingInvitation(invitee.ID, inviter.ID)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "revfpi_a_pending", got.ID)
	})

	t.Run("向きが逆の行は拾わない", func(t *testing.T) {
		got, err := repo.FindPendingInvitation(inviter.ID, invitee.ID)
		require.NoError(t, err)
		assert.Nil(t, got, "inviter と invitee を入れ替えた行を招待として扱っている")
	})

	// **窓に依存しないこと。** 無関係な相手からの招待を 30 件積む。一覧の先頭
	// 20 件を走査する実装だと、ここで元の招待が押し出されて nil になる。
	others := make([]*model.User, 0, 3)
	for i := 0; i < 3; i++ {
		u := insertTestUser(t, fmt.Sprintf("u_revfpi_o%d", i), fmt.Sprintf("revfpio%d", i))
		others = append(others, u)
		defer cleanupUser(t, u.ID)
	}
	for i := 0; i < 30; i++ {
		mk(fmt.Sprintf("revfpi_z_flood_%02d", i), others[i%len(others)].ID, invitee.ID, false, false)
	}

	t.Run("他からの招待を積まれても見失わない", func(t *testing.T) {
		got, err := repo.FindPendingInvitation(invitee.ID, inviter.ID)
		require.NoError(t, err)
		require.NotNil(t, got, "flood で重複排除が破れている (再送が新しい行を作れる)")
		assert.Equal(t, "revfpi_a_pending", got.ID)
	})

	t.Run("一覧は招待だけを新しい順に返す", func(t *testing.T) {
		mk("revfpi_zz_outgoing", invitee.ID, inviter.ID, false, false)
		mk("revfpi_zz_self", invitee.ID, invitee.ID, false, false)
		mk("revfpi_zz_started", inviter.ID, invitee.ID, true, false)
		mk("revfpi_zz_ended", inviter.ID, invitee.ID, false, true)

		got, err := repo.ListPendingInvitations(invitee.ID, "", "", 100)
		require.NoError(t, err)
		require.Len(t, got, 31)
		assert.Equal(t, "revfpi_z_flood_29", got[0].ID)
		assert.Equal(t, "revfpi_a_pending", got[30].ID)
		require.NotNil(t, got[30].User1)
		require.NotNil(t, got[30].User2)

		got, err = repo.ListPendingInvitations(invitee.ID, "", "revfpi_z_flood_01", 100)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, "revfpi_z_flood_00", got[0].ID)

		got, err = repo.ListPendingInvitations(invitee.ID, "", "", 1)
		require.NoError(t, err)
		assert.Len(t, got, 1)

		got, err = repo.ListPendingInvitations(invitee.ID, inviter.ID, "", 100)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "revfpi_a_pending", got[0].ID)
	})

	mk("revfpi_b_started", inviter.ID, invitee.ID, true, false)
	mk("revfpi_c_ended", inviter.ID, invitee.ID, false, true)

	t.Run("開始済み / 終了済みは招待ではない", func(t *testing.T) {
		got, err := repo.FindPendingInvitation(invitee.ID, inviter.ID)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "revfpi_a_pending", got.ID,
			"開始済み / 終了済みの行を pending な招待として返している")
	})
}
