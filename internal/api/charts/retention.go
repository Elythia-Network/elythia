package charts

import (
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/elythia-network/elythia/internal/repository"
)

// SetRetentionRepo wires the repository backing POST /api/retention.
//
// **未配線でも endpoint は生きる** (空配列を返す)。retention の集計ジョブを
// 動かしていないインスタンスでも frontend のダッシュボードが開けるようにする。
func (h *Handler) SetRetentionRepo(r repository.RetentionAggregationRepository) {
	h.retentionRepo = r
}

// Retention returns the recent retention cohorts.
//
// POST /api/retention
//
// 読めないときは upstream と同じく 500 にする (#4666)。
func (h *Handler) Retention(c *echo.Context) error {
	if h.retentionRepo == nil {
		return c.JSON(http.StatusOK, []any{})
	}
	records, err := h.retentionRepo.ListRecent(retentionLimit)
	if err != nil {
		// **DB の障害を空の一覧にしない** (#4666)。
		slog.Error("retention: list failed", "err", err)
		return apierr.JSONInternalError(c)
	}
	out := make([]map[string]any, 0, len(records))
	for _, r := range records {
		out = append(out, map[string]any{
			"createdAt": r.CreatedAt,
			"users":     r.UsersCount,
			"data":      r.Data,
		})
	}
	return c.JSON(http.StatusOK, out)
}

// retentionLimit mirrors upstream `retention.ts` (`take: 30`).
const retentionLimit = 30
