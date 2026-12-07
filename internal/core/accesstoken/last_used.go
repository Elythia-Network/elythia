// Package accesstoken records when app access tokens are used.
package accesstoken

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"
)

// Target is the narrow surface of repository.AccessTokenRepository consumed by
// LastUsedBuffer.
type Target interface {
	TouchLastUsedAt(at map[string]time.Time) error
}

// DefaultTouchInterval is how often one process writes lastUsedAt of the same
// token at most (#3065).
//
// 本家は認証のたびに UPDATE を発行する。Elythia は認証の処理を重くしないよう、
// 同じトークンは 1 分に 1 回までにする。画面は相対の時刻 (「3 分前」) で出すので、
// 1 分の粗さは見えない。
const DefaultTouchInterval = time.Minute

// DefaultFlushInterval is how long a touch waits before it is written.
const DefaultFlushInterval = time.Second

// LastUsedBuffer coalesces the uses of app access tokens into batched writes of
// access_token.lastUsedAt (#3065).
//
// 認証はすべてのリクエストで走るので、使われるたびに書くと書き込みが増える。
// トークンごとに最後に記録した時刻を覚えて、interval の間は記録しない。記録した
// ものは flushIn の後に 1 文でまとめて書く (instance.TouchBuffer と同じ形)。
// 覚えるのはこのプロセスの中だけなので、プロセスが N 個あれば最大で N 回書く。
//
// Stop しないと bg goroutine がリークするので、上位は shutdown フローで Close() を
// 必ず呼ぶ前提 (instance.TouchBuffer と同じ)。
type LastUsedBuffer struct {
	target   Target
	clock    func() time.Time
	interval time.Duration
	flushIn  time.Duration

	mu sync.Mutex
	// pending はまだ書いていない記録 (token id → 使われた時刻)。
	pending map[string]time.Time
	// recorded は最後に記録した時刻。interval より古いものは flush のときに捨てる。
	recorded map[string]time.Time
	// closed=true の後の記録は pending に積まず、その場で書く。閉じた後の pending は
	// 誰も flush しないため (instance.TouchBuffer と同じ、#3662)。
	closed bool

	stopCh chan struct{}
	doneCh chan struct{}
	// armCh は、空だった pending に最初の 1 件が積まれたことを runLoop へ知らせる。
	// 何も積まれていない間はタイマーを動かさない (#4276 と同じ)。
	armCh   chan struct{}
	started atomic.Bool
}

// NewLastUsedBuffer returns a buffer that records each token at most once per
// interval and writes flushIn after the first pending record. Non-positive
// values select DefaultTouchInterval and DefaultFlushInterval.
func NewLastUsedBuffer(target Target, interval, flushIn time.Duration) *LastUsedBuffer {
	if interval <= 0 {
		interval = DefaultTouchInterval
	}
	if flushIn <= 0 {
		flushIn = DefaultFlushInterval
	}
	return &LastUsedBuffer{
		target:   target,
		clock:    time.Now,
		interval: interval,
		flushIn:  flushIn,
		pending:  make(map[string]time.Time),
		recorded: make(map[string]time.Time),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
		armCh:    make(chan struct{}, 1),
	}
}

// Start spawns the background flush goroutine. Calls after the first do
// nothing.
func (b *LastUsedBuffer) Start(ctx context.Context) {
	if !b.started.CompareAndSwap(false, true) {
		return
	}
	go b.runLoop(ctx)
}

// Close stops the background flush goroutine and writes what is pending.
// Without Start it only writes what is pending.
func (b *LastUsedBuffer) Close() {
	b.markClosed()
	if !b.started.Load() {
		b.flushOnce()
		return
	}
	select {
	case <-b.stopCh:
		return
	default:
	}
	close(b.stopCh)
	<-b.doneCh
}

// Touch records that the token with id was used now. It does not wait for
// the write. An empty id is ignored.
func (b *LastUsedBuffer) Touch(id string) {
	if id == "" {
		return
	}
	b.mu.Lock()
	now := b.clock()
	if last, ok := b.recorded[id]; ok && now.Sub(last) < b.interval {
		b.mu.Unlock()
		return
	}
	b.recorded[id] = now
	if b.closed {
		b.mu.Unlock()
		b.write(map[string]time.Time{id: now})
		return
	}
	wasEmpty := len(b.pending) == 0
	b.pending[id] = now
	b.mu.Unlock()
	if wasEmpty {
		select {
		case b.armCh <- struct{}{}:
		default:
		}
	}
}

// FlushNow writes what is pending synchronously. For tests.
func (b *LastUsedBuffer) FlushNow() {
	b.flushOnce()
}

func (b *LastUsedBuffer) markClosed() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
}

func (b *LastUsedBuffer) runLoop(ctx context.Context) {
	defer close(b.doneCh)
	timer := time.NewTimer(b.flushIn)
	timer.Stop()
	defer timer.Stop()
	// armed は timer が動いている間だけ timer.C を指す (nil の channel は選ばれない)。
	var armed <-chan time.Time
	b.mu.Lock()
	if len(b.pending) > 0 {
		timer.Reset(b.flushIn)
		armed = timer.C
	}
	b.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			b.markClosed()
			b.flushOnce()
			return
		case <-b.stopCh:
			b.flushOnce()
			return
		case <-b.armCh:
			if armed == nil {
				timer.Reset(b.flushIn)
				armed = timer.C
			}
		case <-armed:
			armed = nil
			b.flushOnce()
		}
	}
}

func (b *LastUsedBuffer) flushOnce() {
	b.mu.Lock()
	if len(b.pending) == 0 {
		b.mu.Unlock()
		return
	}
	batch := b.pending
	b.pending = make(map[string]time.Time, len(batch))
	// 間引きの記録は interval を過ぎたら要らない。使われなくなったトークンの分が
	// 溜まり続けないよう、ここで捨てる。
	now := b.clock()
	maps.DeleteFunc(b.recorded, func(_ string, last time.Time) bool {
		return now.Sub(last) >= b.interval
	})
	b.mu.Unlock()
	b.write(batch)
}

func (b *LastUsedBuffer) write(batch map[string]time.Time) {
	if err := b.target.TouchLastUsedAt(batch); err != nil {
		slog.Warn("access token last-used flush failed", "tokens", len(batch), "err", err)
	}
}
