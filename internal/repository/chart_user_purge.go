package repository

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

// PerUserChartTables are the chart tables grouped by user id: the hour and day
// tables of perUserNotes, perUserDrive, perUserFollowing, perUserPv and
// perUserReaction. A test checks the list against the tables in the schema
// and against the chart definitions in internal/core/chart/charts.
var PerUserChartTables = []string{
	"__chart__per_user_notes", "__chart_day__per_user_notes",
	"__chart__per_user_drive", "__chart_day__per_user_drive",
	"__chart__per_user_following", "__chart_day__per_user_following",
	"__chart__per_user_pv", "__chart_day__per_user_pv",
	"__chart__per_user_reaction", "__chart_day__per_user_reaction",
}

// DeletedUserChartPurger deletes the per-user chart rows of users that no
// longer exist or are deleted (#4335).
type DeletedUserChartPurger struct {
	db *gorm.DB
}

// NewDeletedUserChartPurger creates a DeletedUserChartPurger.
func NewDeletedUserChartPurger(db *gorm.DB) *DeletedUserChartPurger {
	return &DeletedUserChartPurger{db: db}
}

// PurgeDeletedUserCharts deletes, from every table of PerUserChartTables, the
// rows whose group is not a user that exists and is not deleted. It returns
// how many rows it deleted. A table it fails on does not stop the others; the
// first error is returned after all tables were tried. Once ctx is done the
// running statement is canceled and the remaining ones fail at once.
//
// チャートの表は本家と同じく行を消さないので、消した利用者の行も残り続けていた。
// 利用者を消すたびに消すと、group から始まる索引が無いので 1 人ごとに表を全部読む
// (PostgreSQL 18 の skip scan も選ばれなかった)。毎日の掃除でまとめて、残っている
// 利用者との anti join で 1 表につき 1 回だけ読む。どの経路で消した利用者も (退会、
// リモートの削除、使われなくなったリモートの利用者の掃除、CherryPick の変換など)、
// これより前に消した利用者も、同じ処理で消える。
func (p *DeletedUserChartPurger) PurgeDeletedUserCharts(ctx context.Context) (int64, error) {
	var total int64
	var firstErr error
	for _, table := range PerUserChartTables {
		// 表の名前は上の固定の一覧だけなので、連結しても注入にならない。1 回目 (これまでに
		// 消した利用者の分をまとめて消す) は長くなりうるので、止めるとき (Worker の停止、
		// lock の喪失) に文ごと取り消す (取り消した後の表の文はすぐに失敗する)。
		// maintenance:clean には期限が無いので、それ以外では打ち切られない。
		res := p.db.WithContext(ctx).Exec(`DELETE FROM "` + table + `" c WHERE NOT EXISTS (
			SELECT 1 FROM "user" u WHERE u.id = c."group" AND NOT u."isDeleted")`)
		if res.Error != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("purge %s: %w", table, res.Error)
			}
			continue
		}
		total += res.RowsAffected
	}
	return total, firstErr
}
