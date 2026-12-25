package processors

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// QuoteRevocationDeliverer is the narrow subset of
// core/federation.QuoteRevoker the processor needs.
type QuoteRevocationDeliverer interface {
	DeliverRevocation(job queue.RevokeQuoteApprovalPayload) error
}

// RevokeQuoteApprovalProcessor handles the jobs that deliver the revocation of
// one quote approval after a block (#4557).
type RevokeQuoteApprovalProcessor struct {
	deliverer QuoteRevocationDeliverer
}

// NewRevokeQuoteApprovalProcessor wires the processor with the revoker.
func NewRevokeQuoteApprovalProcessor(d QuoteRevocationDeliverer) *RevokeQuoteApprovalProcessor {
	return &RevokeQuoteApprovalProcessor{deliverer: d}
}

// Handle implements driver.HandlerFunc.
func (p *RevokeQuoteApprovalProcessor) Handle(_ context.Context, t driver.Task) error {
	var job queue.RevokeQuoteApprovalPayload
	if err := json.Unmarshal(t.Payload(), &job); err != nil {
		return fmt.Errorf("decode quote revocation payload: %w: %w", err, driver.ErrSkipRetry)
	}
	if job.AuthorID == "" || job.QuoterID == "" || job.ApprovalID == "" || job.NoteID == "" {
		return fmt.Errorf("quote revocation: incomplete payload: %w", driver.ErrSkipRetry)
	}
	return p.deliverer.DeliverRevocation(job)
}
