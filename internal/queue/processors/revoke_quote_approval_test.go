package processors_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/queue/processors"
)

type stubRevocationDeliverer struct {
	got []queue.RevokeQuoteApprovalPayload
	err error
}

func (d *stubRevocationDeliverer) DeliverRevocation(job queue.RevokeQuoteApprovalPayload) error {
	d.got = append(d.got, job)
	return d.err
}

func TestRevokeQuoteApprovalProcessor(t *testing.T) {
	d := &stubRevocationDeliverer{}
	p := processors.NewRevokeQuoteApprovalProcessor(d)
	run := func(body string) error {
		return p.Handle(context.Background(), driver.RawTask{TypeName: queue.TaskTypeRevokeQuoteApproval, Body: []byte(body)})
	}
	const body = `{"authorId":"a","quoterId":"q","approvalId":"p","noteId":"n","quotingUri":"https://remote.example/notes/1"}`

	assert.NoError(t, run(body))
	assert.Equal(t, []queue.RevokeQuoteApprovalPayload{
		{AuthorID: "a", QuoterID: "q", ApprovalID: "p", NoteID: "n", QuotingURI: "https://remote.example/notes/1"},
	}, d.got)

	// 失敗は再試行させる。
	d.err = errors.New("queue down")
	err := run(body)
	assert.ErrorIs(t, err, d.err)
	assert.NotErrorIs(t, err, driver.ErrSkipRetry)

	// 直らない payload は再試行しない。
	d.got = nil
	for _, bad := range []string{"{", "{}", `{"authorId":"a","quoterId":"q","approvalId":"p"}`} {
		assert.ErrorIs(t, run(bad), driver.ErrSkipRetry, bad)
	}
	assert.Empty(t, d.got)
}
