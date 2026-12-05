package repository

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/model"
)

// homeTL4356Fixture holds the ids of the rows made by setupHomeTL4356.
type homeTL4356Fixture struct {
	viewer, followee, followeeWithReplies, stranger, muted string
	followedChannel                                        string
}

// setupHomeTL4356 makes a viewer who follows three users (one of them muted
// and one with withReplies) and one channel, and notes that exercise each
// condition of the home timeline: visibility, replies, renotes, files,
// channels, mutes.
func setupHomeTL4356(t *testing.T) homeTL4356Fixture {
	t.Helper()
	f := homeTL4356Fixture{
		viewer: "h56_v", followee: "h56_a", followeeWithReplies: "h56_b", stranger: "h56_c", muted: "h56_m",
		followedChannel: "h56_ch1",
	}
	for _, id := range []string{f.viewer, f.followee, f.followeeWithReplies, f.stranger, f.muted} {
		u := insertTestUser(t, id, strings.ReplaceAll(id, "_", ""))
		t.Cleanup(func() { cleanupUser(t, u.ID) })
	}
	for _, ch := range []string{f.followedChannel, "h56_ch2"} {
		owner := f.stranger
		require.NoError(t, testDB.Create(&model.Channel{ID: ch, UserID: &owner, Name: ch}).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "channel" WHERE id = ?`, ch) })
	}
	for _, fl := range []*model.Following{
		{ID: "h56_f1", FollowerID: f.viewer, FolloweeID: f.followee},
		{ID: "h56_f2", FollowerID: f.viewer, FolloweeID: f.followeeWithReplies, WithReplies: true},
		{ID: "h56_f3", FollowerID: f.viewer, FolloweeID: f.muted},
		// 自分自身へのフォロー行 (通常は作られないが、あっても自分のノートを重ねない)
		{ID: "h56_f4", FollowerID: f.viewer, FolloweeID: f.viewer},
	} {
		require.NoError(t, testDB.Create(fl).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "following" WHERE id = ?`, fl.ID) })
	}
	require.NoError(t, testDB.Create(&model.Muting{ID: "h56_mute", MuterID: f.viewer, MuteeID: f.muted}).Error)
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "muting" WHERE id = ?`, "h56_mute") })

	str := func(s string) *string { return &s }
	notes := []*model.Note{
		{ID: "h56_n01", UserID: f.stranger, Visibility: "public"},
		{ID: "h56_n02", UserID: f.viewer, Visibility: "public"},
		{ID: "h56_n03", UserID: f.followee, Visibility: "public"},
		{ID: "h56_n04", UserID: f.followee, Visibility: "home"},
		{ID: "h56_n05", UserID: f.followee, Visibility: "followers"},
		{ID: "h56_n06", UserID: f.followee, Visibility: "specified", VisibleUserIDs: model.StringArray{f.viewer}},
		{ID: "h56_n07", UserID: f.followee, Visibility: "specified", VisibleUserIDs: model.StringArray{f.stranger}},
		// 第三者への返信 (ExcludeRepliesToOthers で落ちる)、自分への返信、自己スレッド
		{ID: "h56_n08", UserID: f.followee, Visibility: "public", ReplyID: str("h56_n01"), ReplyUserID: str(f.stranger)},
		{ID: "h56_n09", UserID: f.followee, Visibility: "public", ReplyID: str("h56_n02"), ReplyUserID: str(f.viewer)},
		{ID: "h56_n10", UserID: f.followee, Visibility: "public", ReplyID: str("h56_n03"), ReplyUserID: str(f.followee)},
		// 純粋なリノート
		{ID: "h56_n11", UserID: f.followee, Visibility: "public", RenoteID: str("h56_n01"), RenoteUserID: str(f.stranger)},
		// フォローしていないチャンネルと、フォローしているチャンネル
		{ID: "h56_n12", UserID: f.followee, Visibility: "public", ChannelID: str("h56_ch2")},
		{ID: "h56_n13", UserID: f.stranger, Visibility: "public", ChannelID: str(f.followedChannel)},
		// withReplies のフォロー先の、第三者への返信
		{ID: "h56_n14", UserID: f.followeeWithReplies, Visibility: "public", ReplyID: str("h56_n01"), ReplyUserID: str(f.stranger)},
		{ID: "h56_n15", UserID: f.followeeWithReplies, Visibility: "public", FileIDs: model.StringArray{"h56_file"}},
		{ID: "h56_n16", UserID: f.muted, Visibility: "public"},
		{ID: "h56_n17", UserID: f.viewer, Visibility: "followers"},
		{ID: "h56_n18", UserID: f.stranger, Visibility: "public"},
		{ID: "h56_n19", UserID: f.followee, Visibility: "public"},
		// フォローしている人が、フォローしているチャンネルに投稿したもの (利用者の枝と
		// チャンネルの枝の両方に当たりうるが、1 回だけ出る)
		{ID: "h56_n20", UserID: f.followee, Visibility: "public", ChannelID: str(f.followedChannel)},
	}
	for _, n := range notes {
		require.NoError(t, testDB.Create(n).Error)
	}
	t.Cleanup(func() {
		for i := len(notes) - 1; i >= 0; i-- {
			testDB.Exec(`DELETE FROM "note" WHERE id = ?`, notes[i].ID)
		}
	})
	return f
}

func homeTL4356IDs(ns []*model.Note) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.ID
	}
	return out
}

// homeTL4356HTLFilter is the filter notes/timeline passes to the DB path.
func homeTL4356HTLFilter(f homeTL4356Fixture) model.TimelineDBFilter {
	return model.TimelineDBFilter{
		ViewerID:                              f.viewer,
		UseMutingSubquery:                     true,
		UseRenoteMutingSubquery:               true,
		ExcludeRepliesToOthers:                true,
		HideFollowersOnlyReplyFromNonFollowee: true,
		FollowedChannelIDs:                    []string{f.followedChannel},
	}
}

// The per-followee form returns exactly the rows of the general form, for the
// filters the timelines pass and every pagination direction (#4356).
func TestNoteRepository_ListHomeTimeline_PerFolloweeMatchesGeneral(t *testing.T) {
	f := setupHomeTL4356(t)
	repo := NewNoteRepository(testDB).(*noteRepository)
	no := false

	filters := map[string]model.TimelineDBFilter{}
	filters["htl"] = homeTL4356HTLFilter(f)
	noChannels := homeTL4356HTLFilter(f)
	noChannels.FollowedChannelIDs = nil
	filters["no followed channels"] = noChannels
	noRenotes := homeTL4356HTLFilter(f)
	noRenotes.WithRenotes = &no
	noRenotes.WithFiles = true
	filters["files only, no renotes"] = noRenotes
	social := homeTL4356HTLFilter(f)
	social.KeepRepliesToViewer = true
	social.KeepHomeFanoutReplies = true
	filters["social home side"] = social
	mutedList := homeTL4356HTLFilter(f)
	mutedList.MutedUserIDs = []string{f.muted}
	mutedList.MutedUserIDsComplete = true
	mutedList.MutedChannelIDs = []string{f.followedChannel}
	filters["mute list and muted channel"] = mutedList
	dupChannel := homeTL4356HTLFilter(f)
	dupChannel.FollowedChannelIDs = []string{f.followedChannel, f.followedChannel}
	filters["duplicate followed channel id"] = dupChannel

	pages := []struct {
		name         string
		limit        int
		since, until string
	}{
		{"newest", 4, "", ""},
		{"all", 50, "", ""},
		{"until", 4, "", "h56_n10"},
		{"since", 4, "h56_n03", ""},
		{"since and until", 50, "h56_n03", "h56_n15"},
	}
	for fname, filter := range filters {
		for _, p := range pages {
			t.Run(fname+"/"+p.name, func(t *testing.T) {
				general := filter
				general.FollowingCountKnown = false
				want, err := repo.ListHomeTimelineUnhydrated(f.viewer, p.limit, p.since, p.until, general)
				require.NoError(t, err)
				perFollowee := filter
				perFollowee.FollowingCountKnown, perFollowee.FollowingCount = true, 3
				got, err := repo.ListHomeTimelineUnhydrated(f.viewer, p.limit, p.since, p.until, perFollowee)
				require.NoError(t, err)
				assert.Equal(t, homeTL4356IDs(want), homeTL4356IDs(got))
			})
		}
	}
}

// The per-followee form returns the expected notes, so the comparison above
// is not between two empty results.
func TestNoteRepository_ListHomeTimeline_PerFolloweeRows(t *testing.T) {
	f := setupHomeTL4356(t)
	filter := homeTL4356HTLFilter(f)
	filter.FollowingCountKnown, filter.FollowingCount = true, 3
	got, err := NewNoteRepository(testDB).(*noteRepository).ListHomeTimelineUnhydrated(f.viewer, 50, "", "", filter)
	require.NoError(t, err)
	// 出ないもの: フォローしていない人 (n01 / n18)、宛先に自分の無い specified (n07)、
	// 他人への返信 (n08 / n14 と自分への n09。HTL は本家どおり返信を「返信でない
	// か自己スレッド」に絞り、withReplies も見ない)、フォローしていないチャンネル
	// (n12)、ミュートした人 (n16)
	assert.Equal(t, []string{"h56_n20", "h56_n19", "h56_n17", "h56_n15", "h56_n13", "h56_n11", "h56_n10", "h56_n06", "h56_n05", "h56_n04", "h56_n03", "h56_n02"}, homeTL4356IDs(got))

	got, err = NewNoteRepository(testDB).(*noteRepository).ListHomeTimelineUnhydrated(f.viewer, 3, "h56_n03", "", filter)
	require.NoError(t, err)
	assert.Equal(t, []string{"h56_n04", "h56_n05", "h56_n06"}, homeTL4356IDs(got), "sinceId より後を古い順に")
}

// The per-followee form is used only when the viewer's following count is
// known and, with the followed channels, at most homeTimelinePerFolloweeMax
// (#4356).
func TestNoteRepository_ListHomeTimeline_PicksFormByFollowingCount(t *testing.T) {
	for _, tc := range []struct {
		name     string
		known    bool
		count    int
		channels []string
		lateral  bool
	}{
		{"at the threshold", true, homeTimelinePerFolloweeMax, nil, true},
		{"above the threshold", true, homeTimelinePerFolloweeMax + 1, nil, false},
		{"at the threshold with channels", true, homeTimelinePerFolloweeMax - 2, []string{"h56_pc1", "h56_pc2"}, true},
		{"channels push it above the threshold", true, homeTimelinePerFolloweeMax - 1, []string{"h56_pc1", "h56_pc2"}, false},
		{"unknown count", false, 0, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := model.TimelineDBFilter{ViewerID: "h56_pick", FollowingCountKnown: tc.known, FollowingCount: tc.count, FollowedChannelIDs: tc.channels}
			sql, _ := recordSQL(t, testDB, func(s *gorm.DB) {
				_, err := NewNoteRepository(s).(*noteRepository).ListHomeTimelineUnhydrated("h56_pick", 10, "", "", filter)
				require.NoError(t, err)
			})
			assert.Equal(t, tc.lateral, strings.Contains(sql, "LATERAL"), sql)
		})
	}
}

// Under the generic plan pgx's reused prepared statements switch to, the
// per-followee form still reads each followee's newest notes through note
// ("userId", id DESC) with the followee as the index condition (#4356).
func TestNoteRepository_ListHomeTimeline_PerFolloweeGenericPlan(t *testing.T) {
	db, m := openPerfIndexSchema(t, "hometl4356")
	require.NoError(t, runMigrate(m.Up))
	// 統計に依らず、問い合わせの形がこの索引でフォローごとに引けるかだけを見る
	// (#4332 のリストの計画のテストと同じ)。
	keepOnlyIndexes(t, db, "note", []string{"IDX_724b311e6f883751f261ebe378", "IDX_note_channelId_id_desc"})
	filter := model.TimelineDBFilter{
		ViewerID: "h56gp_v", UseMutingSubquery: true, UseRenoteMutingSubquery: true,
		ExcludeRepliesToOthers: true, FollowingCountKnown: true, FollowingCount: 3,
		FollowedChannelIDs: []string{"h56gp_ch1", "h56gp_ch2"},
	}
	sql, vars := recordSQL(t, db, func(s *gorm.DB) {
		_, err := NewNoteRepository(s).(*noteRepository).ListHomeTimelineUnhydrated("h56gp_v", 10, "", "", filter)
		require.NoError(t, err)
	})
	require.Contains(t, sql, "LATERAL", "フォローごとの LATERAL の形になっていない")
	plan := genericPlan(t, db, sql, vars)
	assert.Contains(t, plan, "IDX_724b311e6f883751f261ebe378", "フォローごとのノートを (userId, id DESC) で引いていない:\n%s", plan)
	// 外側の u の列を条件にして引いていること。条件なしで索引全体を読む計画でも名前は
	// 出る。PostgreSQL 18 は UNION の先頭の枝が $1 なので (($1))::text と表示する。
	// 版で表示が変わっても通るよう、u.uid の形も受ける。
	assert.Regexp(t, `Index Cond: \(\("userId"\)::text = \(\(?(\$1|u\.uid)\)?\)::text\)`, plan, fmt.Sprintf("フォロー先の userId で索引を引いていない:\n%s", plan))
	// フォローしているチャンネルも 1 つずつ ("channelId", id DESC) で引く。IN (...) の
	// まま引くと、主キーを読んで絞るか、チャンネルの全ノートを並べ替える形になる。
	// 外側の c の列は、PostgreSQL 18 では DISTINCT の元の式 ((unnest($N)))::text で
	// 表示される。条件なしで索引全体を読む計画では、この Index Cond は出ない。
	assert.Contains(t, plan, "IDX_note_channelId_id_desc", "チャンネルのノートを (channelId, id DESC) で引いていない:\n%s", plan)
	assert.Regexp(t, `Index Cond: \(\("channelId"\)::text = \(*(c\.cid|unnest\(\$\d+\))\)*(::text)?\)`, plan, fmt.Sprintf("チャンネルごとに索引を引いていない:\n%s", plan))
	// 外側・フォローごと・チャンネルごとの 3 つ
	assert.GreaterOrEqual(t, strings.Count(plan, "Limit"), 3, "フォローごと・チャンネルごとに上から引く形になっていない:\n%s", plan)
	assert.NotRegexp(t, `Seq Scan on note\b`, plan, "note を全部読む:\n%s", plan)
}
