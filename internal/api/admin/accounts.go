package admin

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
)

// AccountsDelete handles POST /api/admin/accounts/delete.
func (h *Handler) AccountsDelete(c *echo.Context) error {
	var req struct {
		UserID string `json:"userId"`
	}
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		// 本家は paramDef の ajv 検査で 400 にする (#3330)。
		return apierr.JSONInvalidParam(c)
	}
	// root / system アカウントの削除は連合を壊すため拒否する (#parity review F1)。
	// **判定できないときは 500 に倒す** — 分からないまま不可逆な削除を通さない。
	switch protected, undetermined := h.isProtectedAccount(req.UserID); {
	case undetermined:
		return apierr.JSONInternalError(c)
	case protected:
		return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "Cannot delete a root or system account.", "1fb7cb09-d46a-4fff-b8df-057708cce513"))
	}
	// #2230: local user は物理削除 (Soft=false)、remote user は tombstone (Soft=true)。
	user, _ := h.userRepo.FindByID(req.UserID)
	if err := h.markAccountDeleted(req.UserID, user); err == nil {
		// 論理削除直後の auth bypass 防止 (#965)。target の全 token cache
		// entry を即時 invalidate して 30s stale window を消す。DB 更新が
		// 失敗したケースでは cache を触る理由がないので、err 成功時のみ。
		h.invalidateUserTokenCache(req.UserID)
		h.revokeUserStreams(req.UserID)
		h.logUserAction(c, moderationlog.LogDeleteAccount, req.UserID)
	}
	// 積めなかったことは scheduleAccountCascade がログに残す。管理画面の削除は、flag が
	// 立っていれば成功として返す (もう一度消せば積み直せる)。
	_ = h.scheduleAccountCascade(req.UserID, user != nil && user.Host != nil)
	return c.NoContent(http.StatusNoContent)
}

// markAccountDeleted flags the account deleted, for admin/accounts/delete and
// admin/delete-account. user is the row read before the update, or nil when it
// could not be read.
//
// **リモートの利用者は isDeleted だけを立てる** (#4106)。本家の
// DeleteAccountService と同じ。以前は凍結も立てていたので、管理画面に凍結と
// 出て、凍結の解除 (削除済みは断る) もできなかった。削除した利用者から届く
// アクティビティは isDeleted で捨て、照会し直してもプロフィールを取り直さない
// (resolver の refreshActor。本家の updatePerson と同じ) ので、凍結を立てなくても
// 連合から復活しない。プロフィールが users/show や検索に出るのは本家と同じ。
//
// ローカルの利用者は凍結も立て、モデレーターの判断として刻む (#2973)。退会から
// 資格情報の失効までの間、ログインを止めているのが isSuspended のため。行を
// 読めなかったときもローカルとして扱う (止める側に倒す)。
func (h *Handler) markAccountDeleted(userID string, user *model.User) error {
	if user != nil && !user.IsLocal() {
		return h.userRepo.UpdateUser(userID, map[string]any{"isDeleted": true})
	}
	if err := h.userRepo.UpdateUser(userID, map[string]any{"isSuspended": true, "isDeleted": true}); err != nil {
		return err
	}
	h.recordLocalSuspensionOrigin(userID)
	return nil
}

// AccountsFindByEmail handles POST /api/admin/accounts/find-by-email.
// user_profile.email 列を検索して、紐づく user を返す。本家 Misskey の
// admin/accounts/find-by-email と同等。
func (h *Handler) AccountsFindByEmail(c *echo.Context) error {
	var req struct {
		Email *string `json:"email"`
	}
	if err := c.Bind(&req); err != nil || req.Email == nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("INVALID_PARAM", "email is required.", "3d81ceae-475f-4600-b2a8-2bc116157532"))
	}
	// 空のemailは、本家と同じくUSER_NOT_FOUNDにする (#3861)。本家のparamDefは
	// minLengthを持たず、空文字で引いて見つからない。emailが空の利用者には
	// 当てない。
	if *req.Email == "" {
		return c.JSON(http.StatusBadRequest, apierr.Error("USER_NOT_FOUND", "No such user who has the email address.", "cb865949-8af5-4062-a88c-ef55e8786d1d"))
	}
	profile, err := h.userRepo.FindProfileByEmail(*req.Email)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("USER_NOT_FOUND", "No such user who has the email address.", "cb865949-8af5-4062-a88c-ef55e8786d1d"))
	}
	user, err := h.userRepo.FindByID(profile.UserID)
	if err != nil && !repository.IsNotFound(err) {
		// **DB 障害を not-found に丸めない** (#2792)。
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if err != nil {
		return c.JSON(http.StatusBadRequest, apierr.Error("USER_NOT_FOUND", "No such user who has the email address.", "cb865949-8af5-4062-a88c-ef55e8786d1d"))
	}
	// upstream admin/accounts/find-by-email.ts は pack(user, null,
	// {schema:'UserDetailedNotMe'}) (includeSecrets 無し) を返すため email /
	// emailVerified / securityKeysList は含めない。packAdminUser を使うとこれら
	// includeSecrets 限定 field が漏れる (#1847、#1822 と同 class)。UserDetailed に
	// 揃えて過剰露出を防ぐ (ShowUsers と同方針)。生 model.User の内部 field
	// (inbox/sharedInbox/usernameLower) も UserDetailed では出ない。
	// 閲覧者は null なので、カウントのゲート・ピン留め・移行先も匿名の閲覧者として
	// 扱う (呼んだ管理者には非公開のカウントを見せない、#3330)。
	return c.JSON(http.StatusOK, h.packUserAnonymous(c.Request().Context(), user, profile))
}

// DeleteAccount handles POST /api/admin/delete-account. AccountsDelete と
// 機能的には同じだが、本家 Misskey が両 endpoint を持つので互換性のため
// 別 handler として保持する。
func (h *Handler) DeleteAccount(c *echo.Context) error {
	var req struct {
		UserID string `json:"userId"`
	}
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		// 本家は paramDef の ajv 検査で 400 にする (#3330)。
		return apierr.JSONInvalidParam(c)
	}
	// root / system アカウントの削除は連合を壊すため拒否する (#parity review F1)。
	// **判定できないときは 500 に倒す** — 分からないまま不可逆な削除を通さない。
	switch protected, undetermined := h.isProtectedAccount(req.UserID); {
	case undetermined:
		return apierr.JSONInternalError(c)
	case protected:
		return c.JSON(http.StatusBadRequest, apierr.Error("ACCESS_DENIED", "Cannot delete a root or system account.", "1fb7cb09-d46a-4fff-b8df-057708cce513"))
	}
	// AP Delete(actor) 配信のため、更新前に user を控える (#1759)。
	user, _ := h.userRepo.FindByID(req.UserID)
	if err := h.markAccountDeleted(req.UserID, user); err == nil {
		// AccountsDelete と同じ。target の全 token cache entry を即時
		// invalidate (#965)。
		h.invalidateUserTokenCache(req.UserID)
		h.revokeUserStreams(req.UserID)
		h.logUserAction(c, moderationlog.LogDeleteAccount, req.UserID)
	}
	// upstream DeleteAccountService: local user は物理削除 job の前に、フォロー関係の
	// あるリモートの inbox へ Delete(actor) を配信する (#1759、#4432)。deliver は cascade より先に enqueue され、
	// cascade も note purge を先に行うため実運用では署名鍵が生存した状態で配信される
	// (別 queue ゆえ厳密な順序保証は無い best-effort、upstream も同構造)。
	if user != nil && h.userModerationFed != nil {
		h.userModerationFed.OnUserDeleted(user)
	}
	// #2230: local user (host==nil) は user 行を物理削除 (Soft=false)、remote user は再連合での
	// 復活を防ぐため tombstone として残す (Soft=true)。upstream DeleteAccountService の
	// isLocalUser 分岐に対応する。
	soft := user != nil && user.Host != nil
	_ = h.scheduleAccountCascade(req.UserID, soft) // 失敗はログに残す (上の AccountsDelete と同じ)
	return c.NoContent(http.StatusNoContent)
}

// DeletePluginManagedAccount deletes an account that a plugin manages (#3468),
// with the same effects as admin/delete-account: the account is flagged
// deleted, its tokens and streams are dropped, Delete(actor) is delivered, and
// the cascade deletion is queued.
//
// **管理画面からの削除と同じ流れを通す。** プラグインの経路だけ別に書くと、
// 片方だけ直したときに「この経路で消したアカウントだけ連合に Delete が届かない」
// 類のずれが生まれる。
//
// モデレーションログには残さない。操作したのはモデレーターではなく、
// プラグイン (=運営者が組み込んだコード) なので、誰の判断として記録するかが
// 無い。代わりに slog に残す。
//
// 管理していないアカウントを渡されたら何もせずエラーを返す。呼び出し側
// (core/pluginaccount) が所有を確かめてから呼ぶが、root や普通の利用者を
// この経路で消せないことを、ここでも保証する。
func (h *Handler) DeletePluginManagedAccount(user *model.User) error {
	if user == nil || !user.IsPluginManaged() || !user.IsLocal() {
		return errors.New("admin: not a plugin-managed local account")
	}
	// 後片付けのジョブを積めなかったことは、管理画面からの削除と同じく失敗にしない。
	if err := h.deleteLocalAccount(user); err != nil && !errors.Is(err, ErrCascadeNotQueued) {
		return err
	}
	slog.Info("plugin-managed account deleted", "userId", user.ID, "plugin", *user.ManagedByPlugin)
	return nil
}

// DeleteMigratedAccount deletes a local account that "elythia cherrypick
// convert" was told to delete (#4248), with the same effects as
// admin/delete-account. The root account and system accounts are refused.
//
// 管理画面からの削除と同じ流れを通す (DeletePluginManagedAccount と同じ理由)。
// モデレーションログには残さない。操作したのは移行のコマンドを流した運営者で、
// モデレーターのアカウントが無いので、slog に残す。
func (h *Handler) DeleteMigratedAccount(user *model.User) error {
	if user == nil || !user.IsLocal() {
		return errors.New("admin: not a local account")
	}
	switch protected, undetermined := h.isProtectedAccount(user.ID); {
	case undetermined:
		return errors.New("admin: cannot determine whether the account is protected")
	case protected:
		return errors.New("admin: cannot delete a root or system account")
	}
	// 後片付けのジョブを積めなかったら失敗にする。convert は flag が立った利用者を
	// 処理済みとして数えるので、ここで黙ると行とデータが残ったまま印が付く。
	if err := h.deleteLocalAccount(user); err != nil {
		return err
	}
	slog.Info("account deleted while migrating from CherryPick", "userId", user.ID, "username", user.Username)
	return nil
}

// ErrCascadeNotQueued is returned by DeleteMigratedAccount when the account was
// flagged deleted but its cascade deletion could not be queued. 管理画面から
// もう一度消すと積み直せる。
var ErrCascadeNotQueued = errors.New("admin: the account is flagged deleted, but its cleanup was not queued; delete it again from the admin page")

// deleteLocalAccount flags a local account deleted, drops its tokens and
// streams, delivers Delete(actor) and queues the cascade deletion.
func (h *Handler) deleteLocalAccount(user *model.User) error {
	if err := h.userRepo.UpdateUser(user.ID, map[string]any{"isSuspended": true, "isDeleted": true}); err != nil {
		return fmt.Errorf("admin: flag the account deleted: %w", err)
	}
	h.recordLocalSuspensionOrigin(user.ID)
	h.invalidateUserTokenCache(user.ID)
	h.revokeUserStreams(user.ID)
	if h.userModerationFed != nil {
		h.userModerationFed.OnUserDeleted(user)
	}
	if err := h.scheduleAccountCascade(user.ID, false); err != nil {
		return fmt.Errorf("%w: %w", ErrCascadeNotQueued, err)
	}
	return nil
}

// isProtectedAccount reports whether the given user ID is an account that must
// never be deleted: the instance root account or a local system account
// (instance.actor / relay.actor / proxy.actor 等)。upstream DeleteAccountService
// の `meta.rootUserId === user.id` (root) と `user.host === null &&
// username.includes('.')` (system account) ガードに対応する (#parity review F1)。
// Returns false when the user cannot be resolved.
func (h *Handler) isProtectedAccount(userID string) (protected bool, undetermined bool) {
	if h.userRepo == nil || userID == "" {
		return false, false
	}
	// **判定できないときは「分からない」を返す (#2792 / #3037)。**
	//
	// かつては meta / user の lookup 失敗を黙って握り潰して false を返して
	// いた。本番の root は `isRoot = false` (列を足した migration より後に
	// 作られていない) なので **meta が唯一の判定材料**で、そこを読めない窓では
	// root の保護が発火しない。通ると `user` 行が削除され、`meta.rootUserId` が
	// 消えた ID を指したまま残って API 経由で復旧できなくなる。
	//
	// 同じ不変条件を守る `i/delete-account` / `targetIsRoot` /
	// `suspend-user` / `show-user` は #3037 で「判定できない → 500」に直って
	// おり、**admin の削除経路だけが取り残されていた**。
	if h.metaRepo != nil {
		meta, err := h.metaRepo.Fetch()
		if err != nil {
			slog.Error("admin: cannot determine whether the target is root", "userId", userID, "err", err)
			return false, true
		}
		if meta != nil && meta.RootUserID != nil && *meta.RootUserID == userID {
			return true, false
		}
	}
	u, err := h.userRepo.FindByID(userID)
	if err != nil {
		if repository.IsNotFound(err) {
			// 居ないものは保護対象でもない。
			return false, false
		}
		slog.Error("admin: cannot look up the delete target", "userId", userID, "err", err)
		return false, true
	}
	if u == nil {
		return false, false
	}
	if u.IsRoot {
		return true, false
	}
	return isSystemAccountUser(u), false
}

// scheduleAccountCascade queues the background cascade deletion and returns
// the error of the enqueuer after logging it. The admin API ignores it — the
// flag flip is the user-visible source of truth, and deleting again queues
// it again — while "elythia cherrypick convert" reports it (#4248).
func (h *Handler) scheduleAccountCascade(userID string, soft bool) error {
	if h.deleteAccountEnqueuer == nil || userID == "" {
		return nil
	}
	if err := h.deleteAccountEnqueuer.EnqueueDeleteAccount(queue.DeleteAccountPayload{UserID: userID, Soft: soft}); err != nil {
		slog.Warn("admin: enqueue delete-account failed", "userId", userID, "err", err)
		return err
	}
	return nil
}
