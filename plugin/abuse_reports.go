package plugin

import (
	"context"
	"time"
)

/*
 * 通報のイベント (#3182)。
 *
 * 通報が作られたこと・解決されたことをプラグインが知る口。これまでは
 * `admin/abuse-user-reports` を定期的に読みに行くか、system webhook を自分の
 * route へ向けるしかなかった。
 *
 * **観測専用。** handler は通報の受け付けや解決を止めることも、内容を
 * 書き換えることもできない。本体は通報を保存した後 (解決を書いた後) に
 * プラグインの専用キュー (`plugin:<名前>`) へ積むだけで、handler はキューの
 * worker が呼ぶ。handler が遅くても失敗しても、通報の API や連合の受信は
 * 待たないし失敗もしない。通知の handler ([Notifications]) と同じ形。
 */

// AbuseReports registers the handler for abuse report events (#3182).
type AbuseReports interface {
	// Handle sets the handler. 呼ぶのは 1 回だけ (2 回目は前の handler を
	// 置き換える)。[Definition.AbuseReports] を宣言したのに呼ばないと、
	// 起動に失敗する。
	Handle(h AbuseReportHandler)
}

// AbuseReportHandler handles one abuse report event. Returning an error
// retries the delivery later, unless the error wraps [ErrNoRetry] (see
// [NoRetry]).
//
// **at-least-once で届く。** 再試行の回数と間隔は [NotificationHandler] と
// 同じ (初回を含めて 5 回まで、10 秒起点の指数バックオフ)。成功していても
// worker の再起動などで同じイベントがもう一度届くことがあるので、
// [AbuseReportEvent.ID] を使って冪等に書くこと。
//
// **ctx を尊重すること。** ジョブと同じく 1 回の実行に上限がある
// ([JobHandler] を参照)。
type AbuseReportHandler func(ctx context.Context, ev AbuseReportEvent) error

// AbuseReportEventType is the kind of an abuse report event.
//
// 今後種類が増えることがあるので、知らない値は無視すること。
type AbuseReportEventType string

// The abuse report event types delivered to plugins.
const (
	// AbuseReportCreated: a report was created, by a local user
	// (`users/report-abuse`) or by a remote server (an ActivityPub Flag).
	AbuseReportCreated AbuseReportEventType = "created"
	// AbuseReportResolved: a moderator resolved a report
	// (`admin/resolve-abuse-user-report`). 同じ通報を解決し直すと、そのたびに
	// 届く。
	AbuseReportResolved AbuseReportEventType = "resolved"
)

// AbuseReportEvent is one abuse report event.
//
// 通報の本文 (comment) や対象の投稿は持たない。要るなら管理画面の API で
// 取りに行く (`admin/abuse-user-reports` など、モデレーターの権限を持つ
// アカウントとして呼ぶ)。その時点の状態が返るので、イベントの後に解決や
// 削除が起きていればそれが見える。
type AbuseReportEvent struct {
	// ID identifies this event. Retries of the same event carry the same ID.
	// 同じ通報でも、作成と解決 (と解決のし直し) は別の ID になる。
	ID string
	// Type is the kind of event.
	Type AbuseReportEventType
	// ReportID is the abuse report.
	ReportID string
	// TargetUserID is the reported user.
	TargetUserID string
	// ReporterID is the user who reported. リモートの通報では、Flag を送って
	// きた actor (個人とは限らず、送ってきたサーバー自身の actor のこともある)。
	ReporterID string
	// Remote reports whether the report came from another server (an
	// ActivityPub Flag) rather than a local user.
	Remote bool
	// ResolvedAs is how the report was resolved ("accept", "reject", or
	// empty when the moderator left it unset), only for
	// [AbuseReportResolved].
	ResolvedAs string
	// ResolvedBy is the moderator who resolved the report, only for
	// [AbuseReportResolved].
	ResolvedBy string
	// CreatedAt is when the host created the event (when the report was
	// stored or resolved).
	CreatedAt time.Time
}
