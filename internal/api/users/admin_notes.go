package users

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/api/jsnum"
	"github.com/elythia-network/elythia/internal/api/pagination"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	"github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/labstack/echo/v5"
)

// ModLogger records a moderation action unless the same moderator recorded
// it for the same user recently. Satisfied by *core/moderationlog.Service.
type ModLogger interface {
	LogUnlessRecent(ctx context.Context, moderatorID string, t moderationlog.LogType, info map[string]any, targetUserID string, window time.Duration)
}

// adminNotesLogWindow is how long one record of admin/show-user-notes covers
// the same moderator reading the same user (#3424).
const adminNotesLogWindow = 10 * time.Minute

// SetModLog wires the moderation log writer that records investigations
// through admin/show-user-notes (#3424).
func (h *Handler) SetModLog(m ModLogger) { h.modLog = m }

// AdminNotesRequest is the request body for admin/show-user-notes.
type AdminNotesRequest struct {
	UserID           string     `json:"userId"`
	Limit            *jsnum.Int `json:"limit"`
	SinceID          string     `json:"sinceId"`
	UntilID          string     `json:"untilId"`
	SinceDate        *jsnum.Int `json:"sinceDate"`
	UntilDate        *jsnum.Int `json:"untilDate"`
	WithFiles        *bool      `json:"withFiles"`
	WithReplies      *bool      `json:"withReplies"`
	WithRenotes      *bool      `json:"withRenotes"`
	WithChannelNotes *bool      `json:"withChannelNotes"`
}

// AdminNotes handles POST /api/admin/show-user-notes (Elythia only, #3424).
// It lists the public and home notes of a user for a moderator, even when the
// user blocks the moderator. The route is gated by RequireModerator.
//
// 通報の調査のための経路なので、対象からのブロック、調べる人のミュート・ブロック、
// 凍結・退会した人への返信、センシティブなチャンネル、投稿者の「古い投稿を隠す」
// では絞らない。公開範囲は匿名と同じ (公開・ホーム) に固定し、調べる人がフォロワーや
// 宛先でも、フォロワー限定・ダイレクトと、時間でフォロワー限定に降格したものは
// 出さない。
func (h *Handler) AdminNotes(c *echo.Context) error {
	var req AdminNotesRequest
	if err := c.Bind(&req); err != nil || req.UserID == "" {
		return apierr.JSONInvalidParam(c)
	}
	limit, limitOK := pagination.ResolveLimit(req.Limit.IntPtr(), 10, 100)
	if !limitOK {
		return apierr.JSONInvalidParam(c)
	}
	withFiles := req.WithFiles != nil && *req.WithFiles
	withReplies := req.WithReplies != nil && *req.WithReplies
	withRenotes := req.WithRenotes == nil || *req.WithRenotes
	withChannelNotes := req.WithChannelNotes != nil && *req.WithChannelNotes
	if withReplies && withFiles {
		return c.JSON(http.StatusBadRequest, apierr.Error("BOTH_WITH_REPLIES_AND_WITH_FILES", "Specifying both withReplies and withFiles is not supported", "91c8cb9f-36ed-46e7-9ca2-7df96ed6e222"))
	}
	sinceID, untilID, cursorOK := id.NormalizeCursor(h.idGen, req.SinceID, req.UntilID, req.SinceDate.Int64Ptr(), req.UntilDate.Int64Ptr())
	if !cursorOK {
		return apierr.JSONInvalidParam(c)
	}

	target, err := h.userService.ShowByID(req.UserID)
	if err != nil {
		if errors.Is(err, user.ErrUserNotFound) {
			return c.JSON(http.StatusBadRequest, apierr.Error("NO_SUCH_USER", "No such user.", "ddbb89c8-b6de-446c-a741-86bcb6e2d30f"))
		}
		return apierr.JSONInternalError(c)
	}
	viewer := middleware.GetUser(c)

	// 匿名と同じ公開・ホームだけを LIMIT の前に絞る。凍結・退会した人への返信や、
	// センシティブなチャンネルの投稿は落とさない。
	notes, err := h.noteRepo.ListByUserIDForInvestigation(req.UserID, untilID, sinceID, limit, withFiles, withReplies, withRenotes, withChannelNotes)
	if err != nil {
		return apierr.JSONInternalError(c)
	}

	// 調べたことを、調べる人と対象の組ごとに 10 分に 1 回残す。カーソルの有無で
	// 決めると、未来の untilId を付けるだけで記録を避けて最新の投稿を読める。
	// 毎回残すと、1 回の調査で何十件にもなる。
	if h.modLog != nil && viewer != nil {
		h.modLog.LogUnlessRecent(c.Request().Context(), viewer.ID, moderationlog.LogViewUserNotes, moderationlog.UserInfo(target.User), target.User.ID, adminNotesLogWindow)
	}

	out := h.entityPacker.PackNotes(c.Request().Context(), notes, h.idGen, h.instanceLookup(), h.emojiLookup(), h.reactionReader())
	h.fieldRes.Apply(out, viewer)
	// 埋め込んだリノート元・返信先は、調べる人に見えるものだけを出す。第三者の
	// フォロワー限定のノートなどを、この経路から漏らさない。
	h.noteHider.HideForInvestigation(viewer, out)
	return c.JSON(http.StatusOK, out)
}
