package id

import (
	"time"

	"github.com/elythia-network/elythia/internal/misc/colfit"
)

// NormalizeCursor converts upstream Misskey pagination params (sinceId /
// untilId / sinceDate / untilDate) into the (sinceID, untilID) shape that
// mk-go repository layer consumes (#1166)。
//
// upstream `QueryService.makePaginationQuery` は 4 つの param を全て受けて
// SQL の `id > ?` / `id < ?` cursor に展開するが、mk-go の repository 層は
// 歴史的に `sinceID` / `untilID` 文字列だけを受ける shape で、`sinceDate` /
// `untilDate` (Unix ms) は handler 側で bind されても repository に渡らず
// silent ignore されていた。
//
// 本 helper は handler から呼ばれて: sinceID 空 + sinceDate 非 nil の場合に
// `AidxCutoffPrefix(time.UnixMilli(*sinceDate))` で aidx ID 形式 prefix に
// 変換し、repository 層には従来通り (sinceID, untilID) を渡す形を維持する。
// repository 側の signature 変更を全面的に避けるための adapter 層として
// 機能する。
//
// **向きごとに組み合わせる形 (#3369)。** 本家で`ps.untilId ?? (ps.untilDate ? … : null)`
// と書く endpoint (timeline 系など) 用で、`sinceId`と`untilDate`のように向きの違う
// ID と日付を一緒に送ると両方で絞る。本家で makePaginationQuery に日付まで渡す
// endpoint は NormalizeCursorIDFirst を使う。
//
// drop-in 仕様:
//   - sinceID が指定されていれば優先、sinceDate は無視 (= upstream 同様)
//   - sinceDate のみなら ms → aidx prefix に変換して sinceID とする
//   - untilID / untilDate も同パターン
//   - sinceDate / untilDate の 0 は指定なしと同じ (= upstream 同様)
//
// **日付の 0 を時刻 0 のカーソルにしない (#3369)。** 本家は日付を真偽値として
// 見る (`makePaginationQuery` の `sinceDate && untilDate` / `sinceDate` /
// `untilDate`、各 endpoint の `ps.untilDate ? … : null`)。JSON の `0` と `-0` は
// どちらも偽なので、どちらの書き方でも条件を付けない。カーソルにすると
// `untilDate: 0` は空の一覧、`sinceDate: 0` は昇順の全件になって、本家と分かれる。
//
// mk-go の id 生成の既定は aidx (CLAUDE.md Section 6 / `MK_ID=aidx`) なので、
// aidx 以外の generator (meid / meidg / objectid / ulid。aid は時刻の部分が
// 同じなので効く) で動かしている operator
// では本 helper は意図通り機能しない。それらの generator は drop-in 主流路で
// 使われない既知の制限。
//
// **ok=false は列に入らないカーソルで、呼び出し側は 400 を返すこと (#3025)。**
// `pagination.ResolveLimit` と同じ形。NUL を含むカーソルは `id < ?` の bind
// parameter に載せた時点で PostgreSQL が落とすので (本番の pgx extended
// protocol で SQLSTATE 22021)、そのまま渡すと**認証済みの一般利用者が
// パラメータ 1 文字で 500 を起こせる**。
//
// **空に倒して 200 を返してはいけない。** 空文字は「カーソル無し = 先頭から」の
// 意味なので、利用者が指定した位置と無関係なページを正しい応答として返して
// しまう。ok=false のときに返す `""` は「無視しても DB に NUL を渡さない」ための
// 値で、**ページを返してよいという意味ではない**。
func NormalizeCursor(sinceID, untilID string, sinceDate, untilDate *int64) (string, string, bool) {
	if sinceID == "" && sinceDate != nil && *sinceDate != 0 {
		sinceID = AidxCutoffPrefix(time.UnixMilli(*sinceDate))
	}
	if untilID == "" && untilDate != nil && *untilDate != 0 {
		untilID = AidxCutoffPrefix(time.UnixMilli(*untilDate))
	}
	if !colfit.Storable(sinceID) || !colfit.Storable(untilID) {
		return "", "", false
	}
	return sinceID, untilID, true
}

// CursorNormalizer is the signature of NormalizeCursor and
// NormalizeCursorIDFirst, for a handler shared by endpoints of both forms to
// take the one its endpoint needs.
type CursorNormalizer func(sinceID, untilID string, sinceDate, untilDate *int64) (string, string, bool)

// NormalizeCursorIDFirst is NormalizeCursor for the endpoints whose upstream
// passes the dates to QueryService.makePaginationQuery: when sinceID or
// untilID is given, both dates are ignored (#3369).
//
// 本家のページ送りは2通りある。`makePaginationQuery(q, sinceId, untilId,
// sinceDate, untilDate)` は、IDが1つでもあれば日付の分岐に入らない
// (`core/QueryService.ts`)。`sinceId`と`untilDate`を一緒に送ると、`untilDate`を
// 捨てて`sinceId`だけで昇順に返す。一方、timeline系の
// `ps.untilId ?? (ps.untilDate ? … : null)`は向きごとにIDを優先して日付を足すので、
// NormalizeCursorと同じになる。どのendpointがどちらの形かは、本家のソースから
// 作るgolden (`internal/entitycompat/testdata/golden_pagination_cursor.json`) が持つ。
//
// 並びの向き (sinceIDだけなら昇順) はrepositoryが見るので、日付を捨てれば本家と
// 同じ向きになる。日付の0と、列に入らないカーソル (ok=false) の扱いは
// NormalizeCursorと同じ。
func NormalizeCursorIDFirst(sinceID, untilID string, sinceDate, untilDate *int64) (string, string, bool) {
	if sinceID != "" || untilID != "" {
		sinceDate, untilDate = nil, nil
	}
	return NormalizeCursor(sinceID, untilID, sinceDate, untilDate)
}
