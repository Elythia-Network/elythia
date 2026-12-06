package processors

import (
	"context"

	"github.com/elythia-network/elythia/internal/queue"
)

// counted reports n to the running cron job's record (#3050) and returns
// whether it is positive, so a cleanup can write
// `} else if counted(ctx, n) { slog.Info(...) }` and report 0 too.
func counted[T int | int64](ctx context.Context, n T) bool {
	queue.ReportProcessed(ctx, int64(n))
	return n > 0
}
