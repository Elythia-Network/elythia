package admin

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/misc/idnhost"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/server/middleware"
)

// toPunyHost normalizes a host the same way upstream UtilityService.toPuny does
// (domainToASCII(host.toLowerCase()), node:url / UTS#46 mapping)。Go の HTTP client
// が dial する名前 (`idna.Lookup`) と同じ形で、全角英字や U+3002 も畳む。変換でき
// ない不正 host は小文字化のみで返し、後段の FindByHost に「見つからない」と判定させる。
//
// 取り込み側 (`resolver.hostFromURI`) も #2706 で同じ正規化を掛けるので、保存形と
// 引き当ては同じ値になる。**backfill 前に非正規化で保存された行は引けない** —
// この lookup は完全一致で、#2996 以降は acct 経路も同じになった。
// `elythia backfill remote-host` を流すこと。
//
// **既定ポートの扱いだけは違う。** `hostFromURI` は `https://h:443` を `h` として
// 保存するようになったが (連合ゲートの綴り回避を塞ぐため)、`Puny` はポートを
// 剥がさない。ポートを含む host を引き当てるときは、保存側と同じ形にしてから
// 渡すこと。
//
// **実装は `idnhost.Puny` へ委譲する。** 手写しを 3 つ目に増やすと、保存形が
// `idnhost.Puny` に固定された今、drift したときに保存形と引き当てがずれる
// (#2714 review LOW-10)。
func toPunyHost(host string) string { return idnhost.Puny(host) }

// FederationDeleteAllFiles handles POST /api/admin/federation/delete-all-files.
//
// 指定ホストの DriveFile (= リモート user の上げた添付) を一括削除する。
// DriveBulkDeleter physically deletes all drive files of a remote host
// (storage objects + drive usage decrement + row delete). Implemented by
// *core/drive.Service (DeleteAllByHost). 循環依存回避のため interface で受ける。
type DriveBulkDeleter interface {
	DeleteAllByHost(host string) (int64, error)
}

// SetDriveBulkDeleter wires the physical drive purge used by
// federation/delete-all-files (#1772).
func (h *Handler) SetDriveBulkDeleter(d DriveBulkDeleter) { h.driveBulkDeleter = d }

// FederationDeleteAllFiles handles POST /api/admin/federation/delete-all-files.
//
// upstream delete-all-files.ts は host の各 file に driveService.deleteFile を
// 呼び、物理ストレージ (S3 / internal) 削除 + drive 使用量減算 + row 削除を行う。
// mk-go も driveBulkDeleter (= core/drive.Service.DeleteAllByHost) 経由で同等の
// 物理削除を行う (#1772。以前は row のみ削除で S3 オブジェクトが orphan 化 +
// 使用量カウンタが未減算だった)。driveBulkDeleter 未配線時は row のみ削除に
// degrade。host 空 / repo 未配線は no-op 204。
func (h *Handler) FederationDeleteAllFiles(c *echo.Context) error {
	var req struct {
		Host string `json:"host"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	if req.Host == "" {
		return c.NoContent(http.StatusNoContent)
	}
	if h.driveBulkDeleter != nil {
		if _, err := h.driveBulkDeleter.DeleteAllByHost(req.Host); err != nil {
			return apierr.JSONInternalError(c)
		}
		return c.NoContent(http.StatusNoContent)
	}
	if h.driveFileRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	if _, err := h.driveFileRepo.DeleteByHost(req.Host); err != nil {
		return apierr.JSONInternalError(c)
	}
	return c.NoContent(http.StatusNoContent)
}

// FederationRefreshRemoteInstanceMetadata handles POST /api/admin/federation/refresh-remote-instance-metadata.
// InstanceMetadataFetcher (= coreinstance.FetchMetadataService) 経由で指定ホストの
// nodeinfo + iconUrl / faviconUrl を再取得する。fetcher 未設定または host 未指定
// の場合は no-op で 204 を返す (本家 TS も失敗時エラーコードは返さない挙動)。
func (h *Handler) FederationRefreshRemoteInstanceMetadata(c *echo.Context) error {
	var req struct {
		Host string `json:"host"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	if h.instanceMetadataFetcher == nil || req.Host == "" {
		return c.NoContent(http.StatusNoContent)
	}
	host := toPunyHost(req.Host)
	// upstream は findOneBy({host: toPuny(host)}) == null で
	// `throw new Error('instance not found')` (= 500 INTERNAL_ERROR) する。
	// instanceRepo 配線時は事前に存在確認し、未登録 host へのエラーを伝播する。
	if h.instanceRepo != nil {
		if _, err := h.instanceRepo.FindByHost(host); err != nil {
			return apierr.JSONInternalError(c)
		}
	}
	// fetch 失敗はユーザーへ明示的にエラー返す必要はない (upstream も
	// fetchInstanceMetadata を await せず fire-and-forget する)。ログに残して
	// リトライ可能な状態にしておく。
	if err := h.instanceMetadataFetcher.Fetch(host); err != nil {
		slog.Warn("federation refresh metadata failed", "host", host, "err", err)
	}
	return c.NoContent(http.StatusNoContent)
}

// cleanupSuspendedUserRelations performs the local relationship side-effects of
// suspending a user, mirroring upstream UserSuspendService.postSuspend +
// unFollowAll (#1759): delete the user's pending follow requests (both
// directions) and unfollow everyone the user follows (outgoing follows). All
// best-effort — failures are logged but never block the suspend.
func (h *Handler) cleanupSuspendedUserRelations(userID string) {
	if h.followReqRepo != nil {
		if err := h.followReqRepo.DeleteAllByUser(userID); err != nil {
			slog.Warn("admin suspend: delete follow requests failed", "userId", userID, "err", err)
		}
	}
	if h.followingRepo == nil || h.unfollowEnqueuer == nil {
		return
	}
	const pageSize = 100
	const maxBatches = 1000 // safety cap
	untilID := ""
	for batch := 0; batch < maxBatches; batch++ {
		// 積んだジョブが並行して行を消すので、offset ではなく id で送る
		// (FederationRemoveAllFollowing と同じ)。
		// upstream unFollowAll は followerId = user の outgoing follow のみを
		// silent に unfollow する (incoming follower は触らない)。EnqueueUnfollow が
		// 行削除 + Undo(Follow) 連合を worker 側で行う。
		rows, err := h.followingRepo.ListFollowingWithCursor(userID, "", untilID, pageSize, 0)
		if err != nil {
			slog.Warn("admin suspend: list following failed", "userId", userID, "err", err)
			return
		}
		if len(rows) == 0 {
			break
		}
		untilID = rows[len(rows)-1].ID
		for _, f := range rows {
			// 本家 unFollowAll は silent: true で積む (利用者の main stream と
			// Webhook に unfollow を 1 件ずつ出さない)。
			if err := h.unfollowEnqueuer.EnqueueUnfollow(queue.UnfollowPayload{
				FollowerID: f.FollowerID,
				FolloweeID: f.FolloweeID,
				Silent:     true,
			}); err != nil {
				slog.Warn("admin suspend: enqueue unfollow failed",
					"follower", f.FollowerID, "followee", f.FolloweeID, "err", err)
			}
		}
		if len(rows) < pageSize {
			break
		}
	}
}

// FederationRemoveAllFollowing handles POST /api/admin/federation/remove-all-following.
//
// 指定ホストの Follower (= 当インスタンスのローカル user を follow している
// リモート user) を全員 unfollow させる。followerHost = req.Host の Following
// 行を列挙し、各 (followerID, followeeID) ペアごとに per-pair Unfollow ジョブを
// キューに enqueue する。実際の row 削除と Reject(Follow) 配送は worker
// (processors.UnfollowProcessor) が core/following.Service.Unfollow を呼んで
// 行うので、HTTP request はブロックされない。
//
// 旧実装は no-op だったが #587 で本実装化。Misskey TS 本家
// (packages/backend/src/server/api/endpoints/admin/federation/remove-all-following.ts
// が queueService.createUnfollowJob 経由で per-pair queueing する) と挙動を
// 揃える。host 未指定 / 依存未配線の場合は no-op で 204 を返す。
//
// 積んだジョブは worker が並行して行を消すので、読みながら行が減る。offset で送ると
// 減った件数だけ後ろの行を読み飛ばすので、最後に読んだ id より古い行を読む。
func (h *Handler) FederationRemoveAllFollowing(c *echo.Context) error {
	var req struct {
		Host string `json:"host"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	if req.Host == "" || h.followingRepo == nil || h.unfollowEnqueuer == nil {
		return c.NoContent(http.StatusNoContent)
	}
	const pageSize = 100
	const maxBatches = 1000 // safety cap: 100k pairs / request
	untilID := ""
	for batch := 0; batch < maxBatches; batch++ {
		// 本家 admin/federation/remove-all-following.ts は followingsRepository.
		// findBy({ followerHost: host }) で「follower が指定ホストの行」を引く。
		// followerHost で絞るのは ListFollowingByHost なのでこちらを使う
		// (#1544 で federation/{followers,following} の host 列を本家準拠に
		// 訂正した結果、ListFollowersByHost は followeeHost 絞りになった)。
		rows, err := h.followingRepo.ListFollowingByHost(req.Host, untilID, pageSize)
		if err != nil {
			return apierr.JSONInternalError(c)
		}
		if len(rows) == 0 {
			break
		}
		untilID = rows[len(rows)-1].ID
		for _, f := range rows {
			// 本家 remove-all-following は silent: true で積む。
			if err := h.unfollowEnqueuer.EnqueueUnfollow(queue.UnfollowPayload{
				FollowerID: f.FollowerID,
				FolloweeID: f.FolloweeID,
				Silent:     true,
			}); err != nil {
				// enqueue 失敗は個別ペアで握りつぶす - admin 操作の best-effort
				// として残りの enqueue を妨げない。Worker retry が効かないため
				// ログには残しておく。
				slog.Warn("admin: federation/remove-all-following: enqueue failed",
					"host", req.Host,
					"follower", f.FollowerID,
					"followee", f.FolloweeID,
					"err", err)
			}
		}
		if len(rows) < pageSize {
			break
		}
	}
	return c.NoContent(http.StatusNoContent)
}

// federationUpdateInstanceRequest is the JSON shape for
// /api/admin/federation/update-instance. ModerationNote は **pointer** にして
// 「未送信 (nil)」と「明示的に空文字列で clear」を区別する (#675)。
// json.Unmarshal は欠落 field を nil pointer のまま残すので、両者を JSON
// decode 境界で正しく分離できる。string 型だと "" がデフォルト値と区別でき
// ず空文字列で note を消す操作が無視される (元バグ)。
//
// isBlocked / isSilenced は本家の paramDef に無く、本家は知らない項目として
// 無視する。以前は受けてから捨てていたので、型の違う値 (`"isBlocked":"x"`) を
// 400 にしていた。本家と同じく読まない (#3369)。
//
// outboundRoute / outboundAddressFamily は Elythia 独自の追加 (#4511)。管理者だけが
// 送れる。
type federationUpdateInstanceRequest struct {
	Host                  *string `json:"host"`
	IsSuspended           *bool   `json:"isSuspended"`
	ModerationNote        *string `json:"moderationNote"`
	OutboundRoute         *string `json:"outboundRoute"`
	OutboundAddressFamily *string `json:"outboundAddressFamily"`
}

// outboundPolicyChange returns the policy of before with the fields of the
// request applied, and whether the request sends any of them.
func (req federationUpdateInstanceRequest) outboundPolicyChange(before model.Instance) (repository.InstanceOutboundPolicy, bool) {
	p := repository.InstanceOutboundPolicy{
		Route:  orDefaultPolicy(before.OutboundRoute),
		Family: orDefaultPolicy(before.OutboundAddressFamily),
	}
	if req.OutboundRoute != nil {
		p.Route = *req.OutboundRoute
	}
	if req.OutboundAddressFamily != nil {
		p.Family = *req.OutboundAddressFamily
	}
	return p, req.OutboundRoute != nil || req.OutboundAddressFamily != nil
}

// orDefaultPolicy maps an unset column value to "default".
func orDefaultPolicy(s string) string {
	if s == "" {
		return repository.OutboundRouteDefault
	}
	return s
}

// updates derives the GORM Updates(map) payload from the request. Only
// fields explicitly sent in the request are included so the caller can
// "clear" string fields by sending "" (and not "leave unchanged" via
// omitting the field).
//
// upstream Misskey TS の admin/federation/update-instance は wire 上では
// `isSuspended bool` を受けるが、mk-go の `instance` table は
// `suspensionState varchar` enum (`none` / `manuallySuspended` / 等) で
// 管理しており `isSuspended` 列は存在しない (#715 / #724)。boolean を
// enum に変換して GORM Updates 用 map に詰める。
func (req federationUpdateInstanceRequest) updates() map[string]any {
	out := map[string]any{}
	if req.IsSuspended != nil {
		// admin が「suspend する」を選んだら manuallySuspended、解除は none。
		// auto-suspend (goneSuspended / autoSuspendedForNotResponding) はこの
		// 経路では生成されず、別 path で発生する。
		if *req.IsSuspended {
			out["suspensionState"] = string(model.SuspensionStateManuallySuspended)
		} else {
			out["suspensionState"] = string(model.SuspensionStateNone)
		}
	}
	if req.ModerationNote != nil {
		// pointer != nil なら明示的に送信されたので空文字列でも反映する。
		out["moderationNote"] = *req.ModerationNote
	}
	return out
}

// outboundPolicyAttempts bounds how many times setOutboundPolicy re-reads the
// instance when its policy changes between the read and the write.
const outboundPolicyAttempts = 3

// setOutboundPolicy writes the outbound policy fields of req over the policy
// of inst, and returns the policy written, the policy it replaced and whether
// it wrote. It returns repository.ErrNotFound when the instance is gone.
//
// 読んだ値と一致するときだけ書き、外れたら (別の管理者が同時に変えた) 読み直して
// 重ね直す。送られなかった項目を、読んだ古い値で上書きしないため。ログの before も
// 実際に置き換えた値になる。
func (h *Handler) setOutboundPolicy(req federationUpdateInstanceRequest, inst model.Instance) (next, prev repository.InstanceOutboundPolicy, changed bool, err error) {
	if req.OutboundRoute == nil && req.OutboundAddressFamily == nil {
		return next, prev, false, nil
	}
	for attempt := 1; ; attempt++ {
		next, _ = req.outboundPolicyChange(inst)
		prev, _ = federationUpdateInstanceRequest{}.outboundPolicyChange(inst)
		if next == prev {
			return next, prev, false, nil
		}
		ok, err := h.outboundPolicies.SetOutboundPolicyIf(inst.Host, prev, next)
		if err != nil {
			return next, prev, false, err
		}
		if ok {
			return next, prev, true, nil
		}
		if attempt == outboundPolicyAttempts {
			return next, prev, false, fmt.Errorf("the outbound policy of %s kept changing", inst.Host)
		}
		cur, err := h.instanceRepo.FindByHost(inst.Host)
		if err != nil {
			return next, prev, false, err
		}
		inst = *cur
	}
}

// FederationUpdateInstance handles POST /api/admin/federation/update-instance.
//
// Misskey TS 互換 (admin/federation/update-instance.ts) で `isSuspended` 変更時に
// `suspendRemoteInstance` / `unsuspendRemoteInstance`、`moderationNote` 変更時に
// `updateRemoteInstanceNote` の moderation_log を **個別に** 出力する。1 リクエ
// ストで両方変更されれば 2 ログ。`isBlocked` / `isSilenced` は TS 仕様に該当
// type が無いので skip。
//
// instance 行の lookup / 更新は `InstanceRepository` (#676 で DI 化) を経由する。
// 未配線時は no-op で 204 を返す (元の挙動と一貫)。
func (h *Handler) FederationUpdateInstance(c *echo.Context) error {
	if h.instanceRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	var req federationUpdateInstanceRequest
	if err := c.Bind(&req); err != nil || req.Host == nil {
		// 本家は paramDef の ajv 検査で 400 にする (#3330)。
		return apierr.JSONInvalidParam(c)
	}
	// 空のhostは、ほかの存在しないhostと同じく404にする (#3861)。本家の
	// paramDefはminLengthを持たず、空のhostはinstanceが見つからずに500になる
	// 見込み。
	if *req.Host == "" {
		return apierr.JSONNotFound(c)
	}
	// 経路と IPv4/IPv6 (#4511) は管理者だけが変えられる。direct にするとその
	// サーバーへはプロキシを通らずにこのサーバーの IP から出るので、本家の
	// update-instance の権限 (モデレーター) より狭くする。判定できないときの
	// IsAdministrator は false なので、断る側に倒れる。値の検査も、何かを書く前に
	// 済ませる。
	if req.OutboundRoute != nil || req.OutboundAddressFamily != nil {
		me := middleware.GetUser(c)
		if me == nil || h.roleService == nil || !h.roleService.IsAdministrator(me.ID) {
			return apierr.JSONRolePermissionDenied(c)
		}
		if (req.OutboundRoute != nil && !repository.ValidOutboundRoute(*req.OutboundRoute)) ||
			(req.OutboundAddressFamily != nil && !repository.ValidOutboundFamily(*req.OutboundAddressFamily)) {
			return apierr.JSONInvalidParam(c)
		}
		if h.outboundPolicies == nil {
			slog.Error("admin: federation/update-instance: the outbound policies are not wired")
			return apierr.JSONInternalError(c)
		}
	}
	// upstream は lookup 前に toPuny(host) で punycode / 小文字化する。IDN / 大文字
	// host でも instance を引けるよう正規化してから FindByHost / UpdateFields に渡す。
	host := toPunyHost(*req.Host)
	// before snapshot for moderation log diff (`isSuspended` の変化判定 +
	// `moderationNote` の before/after)。
	beforePtr, err := h.instanceRepo.FindByHost(host)
	if errors.Is(err, repository.ErrNotFound) {
		// upstream は instance==null で `throw new Error('instance not found')`
		// (= 500 INTERNAL_ERROR) するが、存在しない host は呼び出し側の誤りなので
		// 404 にする (#3518、docs/divergence/security.md の 7 節)。旧実装の silent
		// 204 には戻さない。
		return apierr.JSONNotFound(c)
	}
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	// 値コピーで snapshot を凍結する: UpdateFields の実装によっては同じ struct
	// を mutate することがあり (例: in-memory mock)、後段の moderation log diff
	// で before/after が両方 after 値になる退行を防ぐ。
	//
	// 注意: 浅 copy なので *string 等の pointer field は参照先を共有する。
	// 現状 log で参照する `SuspensionState string` / `ModerationNote string`
	// は scalar なので問題なし。pointer field を log に含める拡張が入った
	// 時は deep copy への昇格を検討。
	before := *beforePtr
	// 経路と IPv4/IPv6 は、本家の項目より先に書く。失敗したら何も書かずに 500 を
	// 返す (本家の項目の書き込みの失敗は警告だけで 204 だが、経路は効いたと思って
	// 運用されると困るので黙らない)。
	outbound, beforeOutbound, outboundChanged, err := h.setOutboundPolicy(req, before)
	if errors.Is(err, repository.ErrNotFound) {
		return apierr.JSONNotFound(c)
	}
	if err != nil {
		slog.Error("admin: set the outbound policy failed", "host", host, "err", err)
		return apierr.JSONInternalError(c)
	}
	if updates := req.updates(); len(updates) > 0 {
		if err := h.instanceRepo.UpdateFields(host, updates); err != nil {
			// silently 握り潰すと #724 のように DB 列ミスマッチで NO-OP に
			// なって moderation log だけ書き込まれる症状が再発する。warn
			// で残すことで運用者が気付ける。
			slog.Warn("admin: instance UpdateFields failed", "host", host, "err", err)
		} else if req.IsSuspended != nil {
			// suspensionState を更新したら deliver hot path の suspend 判定
			// cache を即時失効し、TTL を待たず配送可否へ反映する (#1407 review)。
			h.invalidateInstanceSuspendCache(host)
		}
	}
	// suspend / unsuspend と moderationNote 変更で個別 log を出す。
	// SuspensionState != "none" を「suspended」と扱う。
	beforeSuspended := before.SuspensionState != model.SuspensionStateNone
	if req.IsSuspended != nil && *req.IsSuspended != beforeSuspended {
		t := moderationlog.LogSuspendRemoteInstance
		if !*req.IsSuspended {
			t = moderationlog.LogUnsuspendRemoteInstance
		}
		h.logModeration(c, t, map[string]any{
			"id":   before.ID,
			"host": before.Host,
		})
	}
	if outboundChanged {
		h.logModeration(c, moderationlog.LogUpdateRemoteInstanceOutboundPolicy, map[string]any{
			"id":     before.ID,
			"host":   before.Host,
			"before": map[string]any{"route": beforeOutbound.Route, "family": beforeOutbound.Family},
			"after":  map[string]any{"route": outbound.Route, "family": outbound.Family},
		})
	}
	if req.ModerationNote != nil && *req.ModerationNote != before.ModerationNote {
		h.logModeration(c, moderationlog.LogUpdateRemoteInstanceNote, map[string]any{
			"id":     before.ID,
			"host":   before.Host,
			"before": before.ModerationNote,
			"after":  *req.ModerationNote,
		})
	}
	return c.NoContent(http.StatusNoContent)
}
