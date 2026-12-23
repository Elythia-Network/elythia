package admin

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
)

// UpdateProxyAccount handles POST /api/admin/update-proxy-account.
//
// 本家 update-proxy-account.ts と同じく proxy system user の profile.description
// を更新する handler (旧 stub は誤って meta.proxyAccountId を書き換えていた、#348)。
// frontend admin/settings 画面の proxyAccountForm が `{ description }` 形式で
// 呼び出すのでこれに合わせる。Response は upstream update-proxy-account.ts と同じく
// MeDetailed schema で返す (#1539)。
func (h *Handler) UpdateProxyAccount(c *echo.Context) error {
	// descriptionは、欠け(変えない)とnull(消す)を見分ける。本家のparamDefは
	// nullableで、本家はnullをそのまま書いて説明を消す。以前は*stringで受けて
	// いたので、nullを欠けと同じに扱い、説明を消せなかった (#3861)。
	var req struct {
		Description json.RawMessage `json:"description"`
	}
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, apierr.InvalidParam("Invalid parameters."))
	}
	var description *string
	present := len(req.Description) > 0
	if present && string(req.Description) != "null" {
		var s string
		if err := json.Unmarshal(req.Description, &s); err != nil {
			return c.JSON(http.StatusBadRequest, apierr.InvalidParam("Invalid parameters."))
		}
		description = &s
	}
	if h.systemAccountFetcher == nil || h.userRepo == nil {
		return c.NoContent(http.StatusNoContent)
	}
	proxy, err := h.systemAccountFetcher.Fetch("proxy")
	if err != nil || proxy == nil {
		return c.JSON(http.StatusInternalServerError, apierr.InternalError())
	}
	if present {
		// **変更前の値を残す。** upstream update-proxy-account.ts は before を null で
		// 記録する (TODO のまま) が、それでは何から何へ変えたかが追えない。形
		// ({before, after}) は同じなので、表示はそのまま使える。
		//
		// **変更前を読めないまま書き込まない** (#4527)。障害のときに書くと、変更前が
		// 空で記録され、何から変えたかが残らない。行が無いときは今までどおり null。
		var before any
		prev, perr := h.userRepo.FindProfileByUserID(proxy.ID)
		switch {
		case perr == nil && prev != nil:
			before = prev.Description
		case perr != nil && !repository.IsNotFound(perr):
			slog.Error("admin/update-proxy-account: cannot load the profile before the update", "userId", proxy.ID, "err", perr)
			return apierr.JSONInternalError(c)
		}
		if err := h.userRepo.UpdateProfile(proxy.ID, map[string]any{"description": description}); err != nil {
			return c.JSON(http.StatusInternalServerError, apierr.InternalError())
		}
		h.logModeration(c, moderationlog.LogUpdateProxyAccountDescription, map[string]any{
			"before": before,
			"after":  description,
		})
	}
	// 更新後 profile を再取得して MeDetailed を返す (upstream schema 'MeDetailed')。
	//
	// 本家は pack(proxy.id, proxy, {schema: 'MeDetailed'}) で、proxy 自身を閲覧者に
	// する。ピン留め・移行先も proxy から見た形で埋め、createdAt と policies など
	// MeDetailed の項目は他の self 経路と同じく meself.Packer.PackMe で揃える (#3330)。
	//
	// 読めないときは、プロフィールの無い MeDetailed を返さない (#4527)。description が
	// 来たときは保存とログが済んでいるが、再試行しても同じ値を書き直し、変更前と変更後が
	// 同じログが1件増えるだけなので、害は小さい。
	profile, perr := h.userRepo.FindProfileByUserID(proxy.ID)
	if perr != nil && !repository.IsNotFound(perr) {
		slog.Error("admin/update-proxy-account: cannot load the profile", "userId", proxy.ID, "err", perr)
		return apierr.JSONInternalError(c)
	}
	ctx := c.Request().Context()
	d := h.entityPacker.PackUserDetailed(proxy, profile, h.idGen)
	if h.detailExtras != nil {
		h.detailExtras.FillDetailedExtras(ctx, proxy, proxy, profile, &d)
	}
	return c.JSON(http.StatusOK, h.selfPacker.PackMe(ctx, d, proxy, profile))
}
