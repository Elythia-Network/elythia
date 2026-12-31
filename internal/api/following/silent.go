package following

import (
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/server/middleware"
)

// SilentFollowItem is one element of following/silent/list.
type SilentFollowItem struct {
	// ID is the cursor for sinceId / untilId. It is regenerated each time the
	// same user follows again.
	ID string `json:"id"`
	// CreatedAt is when the latest silent follow from this user happened,
	// read from ID. It is null when ID cannot be read (no generator, or a row
	// made before the id method was changed).
	CreatedAt *string         `json:"createdAt"`
	Follower  entity.UserLite `json:"follower"`
}

// ListSilent handles POST /api/following/silent/list (Elythia-only, #3466).
//
// It returns the follows toward the caller that succeeded without a
// notification because of followApprovalAction "silentFollow", newest first.
// The parameters are the same as following/requests/list.
func (h *Handler) ListSilent(c *echo.Context) error {
	me := middleware.GetUser(c)
	var req struct {
		Limit     *jsnum.Int `json:"limit"`
		SinceID   string     `json:"sinceId"`
		UntilID   string     `json:"untilId"`
		SinceDate *jsnum.Int `json:"sinceDate"`
		UntilDate *jsnum.Int `json:"untilDate"`
	}
	if err := c.Bind(&req); err != nil {
		return apierr.JSONInvalidParam(c)
	}
	sinceID, untilID, cursorOK := id.NormalizeCursor(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	rows, err := h.followingService.ListSilentFollows(me.ID, limit, sinceID, untilID)
	if err != nil {
		return apierr.JSONInternalError(c)
	}
	items, err := h.packSilent(rows)
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("following/silent/list: load followers failed", "userId", me.ID, "err", err)
		return apierr.JSONInternalError(c)
	}
	return c.JSON(http.StatusOK, items)
}

// packSilent packs silent follows with the followers as UserLite in one
// batch, like packRequests. Rows whose follower no longer exists are dropped.
func (h *Handler) packSilent(rows []*model.SilentFollow) ([]SilentFollowItem, error) {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.FollowerID)
	}
	bundles, err := h.userService.ShowManyByIDs(ids)
	if err != nil {
		return nil, err
	}
	users := make([]*model.User, 0, len(bundles))
	for _, b := range bundles {
		if b != nil && b.User != nil {
			users = append(users, b.User)
		}
	}
	lites := make([]entity.UserLite, len(users))
	ptrs := make([]*entity.UserLite, len(users))
	h.entityPacker.PrimeBadgeRoles(users)
	for i, u := range users {
		lites[i] = h.entityPacker.PackUserLite(u)
		ptrs[i] = &lites[i]
	}
	if h.packer != nil {
		h.packer.FillLites(users, ptrs)
	}
	byID := make(map[string]entity.UserLite, len(users))
	for i, u := range users {
		byID[u.ID] = lites[i]
	}
	out := make([]SilentFollowItem, 0, len(rows))
	for _, r := range rows {
		follower, ok := byID[r.FollowerID]
		if !ok {
			continue
		}
		item := SilentFollowItem{ID: r.ID, Follower: follower}
		if h.idGen != nil {
			if t, err := h.idGen.ParseTime(r.ID); err == nil {
				s := jsdate.ISOString(t)
				item.CreatedAt = &s
			}
		}
		out = append(out, item)
	}
	return out, nil
}
