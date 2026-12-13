package processors

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// ImportResolver applies a queued import row. Implemented by
// *transfer.Importer.
type ImportResolver interface {
	ResolveAndApply(ctx context.Context, req transfer.ResolveRequest) error
}

// importResolveJitter spreads jobs put back to the same time.
const importResolveJitter = 30 * time.Second

// ImportResolveProcessor handles import-resolve jobs (#4426): it resolves
// the remote user of one import row and applies the row.
type ImportResolveProcessor struct {
	resolver ImportResolver
}

// NewImportResolveProcessor wires the processor with the importer.
func NewImportResolveProcessor(resolver ImportResolver) *ImportResolveProcessor {
	return &ImportResolveProcessor{resolver: resolver}
}

// Handle implements driver.HandlerFunc. A permanent failure ends the job
// without a retry; any other error is retried by the queue.
func (p *ImportResolveProcessor) Handle(ctx context.Context, t driver.Task) error {
	if p.resolver == nil {
		return fmt.Errorf("import resolve: processor not configured: %w", driver.ErrSkipRetry)
	}
	payload, err := queue.DecodeImportResolvePayload(t.Payload())
	if err != nil {
		return fmt.Errorf("decode import resolve payload: %w: %w", err, driver.ErrSkipRetry)
	}
	req := transfer.ResolveRequest{
		UserID:      payload.UserID,
		Type:        payload.Type,
		Username:    payload.Username,
		Host:        payload.Host,
		ListID:      payload.ListID,
		WithReplies: payload.WithReplies,
	}
	if payload.QueuedAt > 0 {
		req.QueuedAt = time.UnixMilli(payload.QueuedAt)
	}
	err = p.resolver.ResolveAndApply(ctx, req)
	var backoff *transfer.HostBackoffError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, transfer.ErrPermanent):
		return fmt.Errorf("%w: %w", err, driver.ErrSkipRetry)
	case errors.As(err, &backoff):
		// 時間切れになったドメインを覚えている間は、試行を使わずに後へ回す。
		// 同じドメインのジョブが同じ時刻に一斉に起きないよう、少しずらす。
		d := time.Until(backoff.Until) + rand.N(importResolveJitter)
		return fmt.Errorf("%w: %w", err, driver.Delay(max(d, time.Second)))
	default:
		return err
	}
}
