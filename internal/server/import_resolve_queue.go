package server

import (
	"errors"
	"time"

	corerole "github.com/elythia-network/elythia/internal/core/role"
	coretransfer "github.com/elythia-network/elythia/internal/core/transfer"
	"github.com/elythia-network/elythia/internal/queue"
)

// importResolveQueue queues import rows whose remote user is not in the
// database as import-resolve jobs (#4426). core/transfer does not import
// queue, so the request is converted here.
type importResolveQueue struct {
	client *queue.Client
}

// EnqueueImportResolve implements coretransfer.ResolveEnqueuer.
func (q importResolveQueue) EnqueueImportResolve(req coretransfer.ResolveRequest) error {
	if q.client == nil {
		return errors.New("import resolve: queue client not configured")
	}
	return q.client.EnqueueImportResolve(importResolvePayload(req))
}

// importResolvePayload converts a request into the job payload.
func importResolvePayload(req coretransfer.ResolveRequest) queue.ImportResolvePayload {
	return queue.ImportResolvePayload{
		UserID:      req.UserID,
		Type:        req.Type,
		Username:    req.Username,
		Host:        req.Host,
		ListID:      req.ListID,
		WithReplies: req.WithReplies,
		QueuedAt:    queuedAtMillis(req.QueuedAt),
	}
}

// queuedAtMillis encodes t for the payload; the zero time stays 0.
func queuedAtMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// policyReaderOf returns s as a PolicyReader, or nil when s is nil.
//
// nil の *corerole.Service をそのまま interface に入れると、nil ではない interface に
// なり、Importer の nil の確認をすり抜けて呼んだときに落ちる (buildCore は
// roleService を nil で受けるテストがある)。
func policyReaderOf(s *corerole.Service) coretransfer.PolicyReader {
	if s == nil {
		return nil
	}
	return s
}
