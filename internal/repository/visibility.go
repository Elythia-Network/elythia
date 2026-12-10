package repository

import "gorm.io/gorm"

// applyViewerVisibility appends the core/note.CanSeeNote-equivalent visibility
// predicate to a query over the note table (unqualified columns). Empty
// viewerID means an anonymous viewer, which can only see public/home notes.
//
// visibility IDOR push-down (#1418 / #1439 / #1441 / #1486 / #1487 等) で各
// repository メソッドにコピペされていた同一述語を 1 箇所に集約する (#1454)。
// instance-block / muted-user 等の条件を将来足すときも、ここ 1 箇所を直せば
// 全 push-down 経路に反映されるので drift (条件の食い違い) を防げる。
func applyViewerVisibility(q *gorm.DB, viewerID string) *gorm.DB {
	cond, args := noteVisibleToSQL("", viewerID)
	return q.Where(cond, args...)
}

// noteVisibleToSQL returns the predicate, and its arguments, under which a
// note row is visible to viewerID. col qualifies the note columns: "" for the
// bare columns, `v.` or `"note".` for an alias. Empty viewerID is anonymous
// (public and home only).
//
// **可視性の SQL はここにしか書かない。** core/note.CanSeeNoteFunc と同じ条件で、
// 一覧の経路 (applyViewerVisibility / applyViewerVisibilityExists / リストの
// タイムライン) はすべてこれを使う。以前は 3 か所に書き写していて、1 か所を
// 広げたときに specified の判定が CanSeeNoteFunc と食い違った。
//   - public / home は誰でも
//   - 自分の投稿
//   - followers は、フォローしている、自分への返信、自分へのメンション
//   - specified は、宛先 (visibleUserIds) に自分がいるときだけ。本文でメンション
//     されただけでは見えない
//
// col は呼び出し側のリテラルだけを渡す (文字列で連結するため)。viewerID は bind。
func noteVisibleToSQL(col, viewerID string) (string, []any) {
	c := func(name string) string { return col + `"` + name + `"` }
	if viewerID == "" {
		return c("visibility") + ` IN ('public','home')`, nil
	}
	return `(` + c("visibility") + ` IN ('public','home') ` +
			`OR ` + c("userId") + ` = ? ` +
			`OR (` + c("visibility") + ` = 'followers' AND (` +
			c("userId") + ` IN (SELECT f."followeeId" FROM "following" f WHERE f."followerId" = ?) ` +
			`OR ` + c("replyUserId") + ` = ? ` +
			`OR ? = ANY(` + c("mentions") + `))) ` +
			`OR (` + c("visibility") + ` = 'specified' AND ? = ANY(` + c("visibleUserIds") + `)))`,
		[]any{viewerID, viewerID, viewerID, viewerID, viewerID}
}

// applyViewerVisibilityExists is the correlated-EXISTS variant of
// applyViewerVisibility for tables that list rows referencing notes of mixed
// authors (clip_note / note_reaction). It filters by a CanSeeNote-equivalent
// predicate against the note table aliased `v`, joined on noteIDColumn (e.g.
// `"clip_note"."noteId"`). Empty viewerID = anonymous (public/home only).
//
// noteIDColumn は内部の固定識別子のみを渡すこと (呼び出し側のリテラル)。ユーザー
// 入力を渡さない前提なので文字列連結は injection-safe。viewerID は bind param。
func applyViewerVisibilityExists(q *gorm.DB, noteIDColumn, viewerID string) *gorm.DB {
	cond, args := noteVisibleToSQL(`v.`, viewerID)
	return q.Where(`EXISTS (SELECT 1 FROM "note" v WHERE v."id" = `+noteIDColumn+` AND `+cond+`)`, args...)
}
