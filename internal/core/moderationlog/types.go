// Package moderationlog provides a fire-and-forget audit log writer for
// administrator actions. Each LogType corresponds 1:1 to the values defined
// in upstream Misskey TS (packages/backend/src/types.ts:82-135), and the
// frontend's modlog UI (packages/frontend/src/pages/admin/modlog.ModLog.vue)
// branches on these strings to render type-specific detail panels.
//
// Only the subset that mk-go can actually write today is exposed here:
//   - the corresponding admin handler is implemented, AND
//   - the frontend has a UI branch for it (or the type is part of the TS
//     spec even if the UI falls back to the generic display).
//
// Types defined in upstream but skipped for now:
//   - deleteNote / deletePage / deleteFlash / deleteGalleryPost / deleteChatRoom:
//     out of scope for the current modlog rollout
package moderationlog

import "github.com/elythia-network/elythia/internal/model"

// LogType is the discriminant string persisted as moderation_log.type.
// Values must match Misskey TS verbatim so the shared frontend and any
// federation tooling can interoperate.
type LogType string

const (
	LogUpdateServerSettings LogType = "updateServerSettings"

	// User moderation
	LogSuspend         LogType = "suspend"
	LogUnsuspend       LogType = "unsuspend"
	LogUpdateUserNote  LogType = "updateUserNote"
	LogResetPassword   LogType = "resetPassword"
	LogUnsetMfa        LogType = "unsetMfa"
	LogDeleteAccount   LogType = "deleteAccount"
	LogUnsetUserAvatar LogType = "unsetUserAvatar"
	LogUnsetUserBanner LogType = "unsetUserBanner"

	// Notes
	LogDeleteNote LogType = "deleteNote"

	// Roles
	LogCreateRole   LogType = "createRole"
	LogUpdateRole   LogType = "updateRole"
	LogDeleteRole   LogType = "deleteRole"
	LogAssignRole   LogType = "assignRole"
	LogUnassignRole LogType = "unassignRole"

	// Custom emoji
	LogAddCustomEmoji    LogType = "addCustomEmoji"
	LogUpdateCustomEmoji LogType = "updateCustomEmoji"
	LogDeleteCustomEmoji LogType = "deleteCustomEmoji"

	// Announcements
	LogCreateGlobalAnnouncement LogType = "createGlobalAnnouncement"
	LogCreateUserAnnouncement   LogType = "createUserAnnouncement"
	LogUpdateGlobalAnnouncement LogType = "updateGlobalAnnouncement"
	LogUpdateUserAnnouncement   LogType = "updateUserAnnouncement"
	LogDeleteGlobalAnnouncement LogType = "deleteGlobalAnnouncement"
	LogDeleteUserAnnouncement   LogType = "deleteUserAnnouncement"

	// Ads / invitations
	LogCreateAd         LogType = "createAd"
	LogUpdateAd         LogType = "updateAd"
	LogDeleteAd         LogType = "deleteAd"
	LogCreateInvitation LogType = "createInvitation"

	// Remote instance moderation
	LogSuspendRemoteInstance    LogType = "suspendRemoteInstance"
	LogUnsuspendRemoteInstance  LogType = "unsuspendRemoteInstance"
	LogUpdateRemoteInstanceNote LogType = "updateRemoteInstanceNote"

	// Abuse reports
	LogResolveAbuseReport    LogType = "resolveAbuseReport"
	LogForwardAbuseReport    LogType = "forwardAbuseReport"
	LogUpdateAbuseReportNote LogType = "updateAbuseReportNote"

	// Avatar decorations
	LogCreateAvatarDecoration LogType = "createAvatarDecoration"
	LogUpdateAvatarDecoration LogType = "updateAvatarDecoration"
	LogDeleteAvatarDecoration LogType = "deleteAvatarDecoration"

	// System webhooks
	LogCreateSystemWebhook LogType = "createSystemWebhook"
	LogUpdateSystemWebhook LogType = "updateSystemWebhook"
	LogDeleteSystemWebhook LogType = "deleteSystemWebhook"

	// Abuse report notification recipients
	LogCreateAbuseReportNotificationRecipient LogType = "createAbuseReportNotificationRecipient"
	LogUpdateAbuseReportNotificationRecipient LogType = "updateAbuseReportNotificationRecipient"
	LogDeleteAbuseReportNotificationRecipient LogType = "deleteAbuseReportNotificationRecipient"

	// Drive files of other users, changed by moderators through
	// drive/files/update and drive/files/delete (#3678)。info は本家と同じ
	// {fileId, fileUserId, fileUserUsername, fileUserHost}。
	LogMarkSensitiveDriveFile   LogType = "markSensitiveDriveFile"
	LogUnmarkSensitiveDriveFile LogType = "unmarkSensitiveDriveFile"
	LogDeleteDriveFile          LogType = "deleteDriveFile"

	// Content deletion by moderators
	LogDeleteGalleryPost LogType = "deleteGalleryPost"
	LogDeleteFlash       LogType = "deleteFlash"
	LogDeleteChatRoom    LogType = "deleteChatRoom"

	// Queue (admin/queue/pause・resume、upstream #17436)
	LogPauseQueue  LogType = "pauseQueue"
	LogResumeQueue LogType = "resumeQueue"
	// **clearQueue / promoteQueue も記録する。**
	//
	// かつては「tooling-only, no UI branch」として意図的に飛ばしていたが、
	// `clearQueue` は deliver / inbox の待機・遅延・失敗ジョブを消せる = 連合の
	// 配送が丸ごと落ちる操作で、**誰がやったかが残らない**のは監査として
	// 成り立たない。frontend が未知の型のタイトルを空欄で描く点は、同じ理由で
	// 既に mk-go 独自型 (`resetEmojiApplicationQuota`) を足したときに
	// 「本体の raw 表示はそのまま出るので情報は失われない」と結論している。
	// upstream も両方 `moderationLogService.log` を呼ぶ。
	LogClearQueue   LogType = "clearQueue"
	LogPromoteQueue LogType = "promoteQueue"
	// Elythia 独自。ジョブ 1 件の再試行 (前倒し) と削除。本家は記録しない。
	// info は {queue, jobId, type}。
	LogRetryQueueJob  LogType = "retryQueueJob"
	LogRemoveQueueJob LogType = "removeQueueJob"

	// Misc
	LogUpdateProxyAccountDescription LogType = "updateProxyAccountDescription"

	// **ここから下は upstream に無い (mk-go 独自)。** 上の値は
	// Misskey TS と verbatim で揃える契約だが、カスタム絵文字の申請という
	// 概念自体が upstream に無いので対応する値も存在しない。**汎用表示に
	// 落ちるわけではない** — 見出しは locale を引くだけなので、fork 側に
	// キーを足さないと空欄になる (レビュー M2 で実測)。本体の raw 表示は
	// そのまま出るので情報は失われない。
	//
	// 申請枠の手動リセット (#2962)。info は
	// {userId, userUsername, userHost, reason, usedDay, usedWeek, usedMonth}
	// (キーは窓の名前から組むので、窓が増えればそのぶん増える)。
	// **リセット前の使用数を残す** — 後から採ると必ず 0 になり、「何件使って
	// いた人を戻したか」が分からなくなる。
	//
	// **frontend の modlog は未知の型のタイトルを空欄で描く** (`?? log.type` の
	// フォールバックが無い)。fork 側に `_moderationLogTypes` のキーを足して
	// あるので見出しは出るが、upstream の misskey-js から作る絞り込みの
	// 選択肢には出ない (「全て」でのみ見える)。
	LogResetEmojiApplicationQuota LogType = "resetEmojiApplicationQuota"
	// 消えたインスタンスとのフォロー関係の片付け (#3067)。info は
	// {host, removedFollowers, removedFollowing, removedFollowRequests, remaining}。
	// **取り返しがつかない操作**なので、誰がどのホストの関係を何件消したかを残す
	// (upstream の remove-all-following はログを残さないが、あちらはフォロワーだけで
	// こちらはローカルの利用者のフォローまで消す)。
	LogCleanGoneInstance LogType = "cleanGoneInstance"
	// 連合先ごとの外向きの経路と IPv4/IPv6 の変更 (#4511)。info は
	// {id, host, before: {route, family}, after: {route, family}}。direct にすると
	// そのサーバーへはプロキシを通らずにこのサーバーの IP から出るので、誰がいつ
	// 変えたかを残す。
	LogUpdateRemoteInstanceOutboundPolicy LogType = "updateRemoteInstanceOutboundPolicy"
	// 連合のルール (#3090) の作成 / 更新 / 削除。info は
	// {ruleId, ruleName, rule} (更新は {ruleId, ruleName, before, after})。
	// ルールは受信を拒否・書き換えるので、ホスト単位の設定 (updateServerSettings に
	// 残る) と同じく誰がいつ変えたかを残す。
	LogCreateFederationRule LogType = "createFederationRule"
	LogUpdateFederationRule LogType = "updateFederationRule"
	LogDeleteFederationRule LogType = "deleteFederationRule"
	// DB のバックアップの管理画面 (#3462)。閲覧も含めて、成立した操作を残す
	// (Log は非同期で、書き込みの失敗は警告のログだけになる)。
	// バックアップには利用者の秘密鍵・token・パスワードの hash が入るので、
	// 誰がいつ一覧を見て、どの世代を落としたか・消したかを追えるようにする。
	// info は listBackups が {generationCount, totalBytes}、takeBackup が {}、
	// verifyBackup が {generationId}、deleteBackup が {generationId, freedBytes}
	// (途中で失敗したら partial: true)、downloadBackup が
	// {generationId, via, size, encrypted}。
	LogListBackups    LogType = "listBackups"
	LogTakeBackup     LogType = "takeBackup"
	LogVerifyBackup   LogType = "verifyBackup"
	LogDeleteBackup   LogType = "deleteBackup"
	LogDownloadBackup LogType = "downloadBackup"
	// 画面からのリストア (#3463 (6c))。バックアップ用のサービスが書く。準備を始めた
	// ときは今の DB に、名前を入れ替えた後は戻した DB に書く (どちらの DB を見ても、
	// 誰がいつ戻したかが分かるように)。info は {generationId, opId, phase}
	// (phase は "prepare" か "switch")。
	LogRestoreBackup LogType = "restoreBackup"
	// 画面からのロールバック (#3463 (6d))。書く DB はリストアと同じ (準備は今の DB、
	// 入れ替えた後は戻した DB)。info は {database, from, keptAs, opId, phase}。
	// from は戻した先の退避した DB の名前、keptAs は今の DB を脇へ置いた名前。
	LogRollbackBackup LogType = "rollbackBackup"
	// 退避した DB の一覧 (#3463 (6d)、admin/backup/restore/candidates)。listBackups と
	// 同じく閲覧も残す。本体が書く。info は {databaseCount}。
	LogListKeptDatabases LogType = "listKeptDatabases"
	// 配送のブレーカーを手で閉じた (#3048 の admin/federation/close-delivery-breaker)。
	// info は {host}。止まっていた配送を再開させる書き込みなので、誰がいつどの
	// ホストへの配送を戻したかを残す。
	LogCloseDeliveryBreaker LogType = "closeDeliveryBreaker"
	// 承認制の登録 (#2555) の審査。info は {applicationId}。承認は登録
	// (registration_ticket の発行) につながるので、申請の行の processedById だけで
	// なく、他の操作と同じ時系列に残す。
	LogApproveSignupApplication LogType = "approveSignupApplication"
	LogRejectSignupApplication  LogType = "rejectSignupApplication"
	// ドライブのファイルのオブジェクトストレージへの移行 (#4179) の 4 つの処理を始めた
	// (#4184)。info は空。全ファイルの置き場所を変える操作なので、誰がいつ始めたかを
	// 残す。開始だけを残し、ジョブの進み具合は status で読む。
	LogMigrateDriveFilesToObjectStorage LogType = "migrateDriveFilesToObjectStorage"
	LogVerifyMigratedDriveFiles         LogType = "verifyMigratedDriveFiles"
	LogPurgeLocalDriveFiles             LogType = "purgeLocalDriveFiles"
	LogRestoreMigratedDriveFiles        LogType = "restoreMigratedDriveFiles"
	// ローカルへ戻したファイルがバケットに残した写しを消す処理を始めた (#4197)。info は空。
	LogCleanupRestoredDriveFileCopies LogType = "cleanupRestoredDriveFileCopies"
	// モデレーターが admin/show-user-notes で利用者の投稿を調べた (#3424)。
	// info は UserInfo(対象) の {userId, userUsername, userHost}。対象からのブロックを
	// 越えて読む経路なので、誰がいつ誰の投稿を見たかを残す。同じ調べる人と対象の組は
	// 10 分に 1 回 (Service.LogUnlessRecent)。
	LogViewUserNotes LogType = "viewUserNotes"
)

// UserInfo builds the standard {userId, userUsername, userHost} info
// payload used by user-targeted moderation log entries (suspend,
// updateUserNote, resetPassword, deleteAccount, ...). The Misskey TS
// frontend reads these keys verbatim — do not rename. nil-safe so
// callers can hand it the result of a possibly-failing lookup without
// pre-checking.
func UserInfo(u *model.User) map[string]any {
	if u == nil {
		return map[string]any{}
	}
	return map[string]any{
		"userId":       u.ID,
		"userUsername": u.Username,
		"userHost":     u.Host,
	}
}
