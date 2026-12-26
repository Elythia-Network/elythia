package mkqdriver

import (
	"context"
	"errors"
	"fmt"

	"github.com/elythia-network/mkq"

	"github.com/elythia-network/elythia/internal/queue/driver"
)

// Client implements driver.Client and driver.BulkClient over a Driver's pre-defined
// *mkq.Queue handles.
type Client struct {
	driver *Driver
}

// Enqueue routes (taskType, payload) to the mkq.Queue named by
// opts.WithQueue. Without an explicit Queue the call returns an error:
// every queue must be Define'd ahead of time, so there is no "default"
// routing to fall back on.
//
// Unique-key dedup hits surface as ErrDuplicateJob from mkq; we
// translate that into a successful Enqueue (the caller asked for
// at-most-once within the window and got it).
func (c *Client) Enqueue(ctx context.Context, taskType string, payload []byte, opts ...driver.EnqueueOption) error {
	o := driver.ApplyEnqueueOptions(opts)
	if o.Queue == "" {
		return fmt.Errorf("mkqdriver: Enqueue requires WithQueue (taskType=%q)", taskType)
	}
	q := c.driver.queueFor(o.Queue)
	if q == nil {
		return fmt.Errorf("mkqdriver: unknown queue %q (taskType=%q)", o.Queue, taskType)
	}

	addOpts := toMkqAddOptions(o, taskType, payload)
	err := addFramed(framePayload(taskType, payload, o.VerbatimJSONPayload), taskType, payload, func(f framedPayload) error {
		f.Delayed = o.ProcessIn > 0
		_, err := q.Add(ctx, f, addOpts...)
		return err
	})
	if err != nil {
		if errors.Is(err, mkq.ErrDuplicateJob) {
			// TTL 内の重複 enqueue は black-hole 扱い。
			return nil
		}
		return err
	}
	return nil
}

// EnqueueBulk implements driver.BulkClient with mkq's AddBulkWithStatus. One
// call is one pipeline as long as payloads has at most 1000 entries (mkq
// splits a longer one).
func (c *Client) EnqueueBulk(ctx context.Context, taskType string, payloads [][]byte, opts ...driver.EnqueueOption) (int, error) {
	if len(payloads) == 0 {
		return 0, nil
	}
	o := driver.ApplyEnqueueOptions(opts)
	if o.Queue == "" {
		return 0, fmt.Errorf("mkqdriver: EnqueueBulk requires WithQueue (taskType=%q)", taskType)
	}
	q := c.driver.queueFor(o.Queue)
	if q == nil {
		return 0, fmt.Errorf("mkqdriver: unknown queue %q (taskType=%q)", o.Queue, taskType)
	}
	entries := make([]mkq.BulkJob[framedPayload], len(payloads))
	for i, payload := range payloads {
		f := framePayload(taskType, payload, o.VerbatimJSONPayload)
		f.Delayed = o.ProcessIn > 0
		entries[i] = mkq.BulkJob[framedPayload]{Payload: f, Opts: toMkqAddOptions(o, taskType, payload)}
	}
	results, err := q.AddBulkWithStatus(ctx, entries)
	if err != nil {
		// 積む前の検査で落ちたので、まだ何も送っていない。壊れた JSON を以前の形に
		// 戻す (addFramed) のは Enqueue に任せ、1 件ずつ積み直す。
		return c.enqueueEach(ctx, taskType, payloads, opts)
	}
	failed, firstErr := 0, error(nil)
	for i, r := range results {
		switch {
		case r.Err == nil:
		case r.Status == mkq.AddStatusFailed:
			// 積まれていないと分かっているものだけ、1 件ずつ積み直す。1 件の Add なら
			// go-redis が待って送り直す応答 (LOADING など) も、まとめて送ると失敗で
			// 返るため。Redis に届かないままなら、ここの 1 件目で止まる。
			if err := c.Enqueue(ctx, taskType, payloads[i], opts...); err != nil {
				if firstErr != nil {
					return failed, firstErr
				}
				return i, err
			}
		default:
			// 積まれたかどうか分からない。送り直すと二重に配るので、送り直さない。
			// 後ろの、積まれていないと分かっているものは積む。
			if firstErr == nil {
				failed, firstErr = i, r.Err
			}
		}
	}
	return failed, firstErr
}

func (c *Client) enqueueEach(ctx context.Context, taskType string, payloads [][]byte, opts []driver.EnqueueOption) (int, error) {
	for i, payload := range payloads {
		if err := c.Enqueue(ctx, taskType, payload, opts...); err != nil {
			return i, err
		}
	}
	return 0, nil
}

// Close is a no-op at the Client level — the underlying *mkq.Client
// is owned by the parent Driver, which owns the connection pool.
func (c *Client) Close() error { return nil }
