package accesstoken

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeTarget struct {
	mu    sync.Mutex
	calls []map[string]time.Time
	err   error
	wrote chan struct{}
}

func newFakeTarget() *fakeTarget { return &fakeTarget{wrote: make(chan struct{}, 16)} }

func (f *fakeTarget) TouchLastUsedAt(at map[string]time.Time) error {
	f.mu.Lock()
	f.calls = append(f.calls, at)
	f.mu.Unlock()
	f.wrote <- struct{}{}
	return f.err
}

func (f *fakeTarget) snapshot() []map[string]time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]time.Time(nil), f.calls...)
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestBuffer(target Target) (*LastUsedBuffer, *fakeClock) {
	clock := &fakeClock{now: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)}
	b := NewLastUsedBuffer(target, time.Minute, time.Hour)
	b.clock = clock.Now
	return b, clock
}

// 同じトークンは interval の間に 1 回だけ記録し、別のトークンは別に数える。
// 記録は 1 回の書き込みにまとめる。
func TestLastUsedBuffer_ThrottlesPerToken(t *testing.T) {
	target := newFakeTarget()
	b, clock := newTestBuffer(target)
	t0 := clock.Now()
	b.Touch("a")
	clock.Advance(59 * time.Second)
	b.Touch("a")
	b.Touch("b")
	b.Touch("")
	b.FlushNow()
	require.Equal(t, []map[string]time.Time{{"a": t0, "b": t0.Add(59 * time.Second)}}, target.snapshot())

	// interval を過ぎたら、もう一度記録する。b はまだ interval の中。
	clock.Advance(time.Second)
	b.Touch("a")
	b.Touch("b")
	b.FlushNow()
	assert.Equal(t, map[string]time.Time{"a": t0.Add(time.Minute)}, target.snapshot()[1])

	// 何も積まれていなければ書かない。
	b.FlushNow()
	assert.Len(t, target.snapshot(), 2)
}

// interval を過ぎた間引きの記録は、flush のときに捨てる (溜まり続けない)。
func TestLastUsedBuffer_ForgetsOldRecords(t *testing.T) {
	b, clock := newTestBuffer(newFakeTarget())
	b.Touch("old")
	clock.Advance(30 * time.Second)
	b.Touch("new")
	clock.Advance(30 * time.Second)
	b.Touch("trigger")
	b.FlushNow()
	b.mu.Lock()
	defer b.mu.Unlock()
	assert.NotContains(t, b.recorded, "old")
	assert.Contains(t, b.recorded, "new")
	assert.Contains(t, b.recorded, "trigger")
}

// 積まれてから flushIn の後に、bg goroutine が書く。
func TestLastUsedBuffer_FlushesAfterInterval(t *testing.T) {
	target := newFakeTarget()
	b := NewLastUsedBuffer(target, time.Minute, 10*time.Millisecond)
	b.Start(context.Background())
	b.Start(context.Background())
	defer b.Close()
	b.Touch("a")
	select {
	case <-target.wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("not flushed")
	}
	calls := target.snapshot()
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0], "a")
}

// Close で残りを書き、閉じた後の記録はその場で書く (誰も flush しないため)。
func TestLastUsedBuffer_CloseFlushesAndWritesThrough(t *testing.T) {
	for _, started := range []bool{true, false} {
		target := newFakeTarget()
		b, clock := newTestBuffer(target)
		if started {
			b.Start(context.Background())
		}
		b.Touch("a")
		b.Close()
		b.Close()
		require.Len(t, target.snapshot(), 1, "started=%v", started)
		clock.Advance(time.Minute)
		b.Touch("b")
		calls := target.snapshot()
		require.Len(t, calls, 2, "started=%v", started)
		assert.Equal(t, map[string]time.Time{"b": clock.Now()}, calls[1])
	}
}

// ctx が終わったら残りを書いて止まり、以後はその場で書く。
func TestLastUsedBuffer_StopsWithContext(t *testing.T) {
	target := newFakeTarget()
	b, _ := newTestBuffer(target)
	b.Touch("a")
	ctx, cancel := context.WithCancel(context.Background())
	b.Start(ctx)
	cancel()
	<-b.doneCh
	require.Len(t, target.snapshot(), 1)
	b.Touch("b")
	assert.Len(t, target.snapshot(), 2)
}

// 書き込みに失敗しても止まらず、次の記録は書く。
func TestLastUsedBuffer_KeepsGoingAfterError(t *testing.T) {
	target := newFakeTarget()
	target.err = errors.New("db down")
	b, _ := newTestBuffer(target)
	b.Touch("a")
	b.FlushNow()
	target.err = nil
	b.Touch("b")
	b.FlushNow()
	assert.Len(t, target.snapshot(), 2)
}

func TestNewLastUsedBuffer_Defaults(t *testing.T) {
	b := NewLastUsedBuffer(newFakeTarget(), 0, -1)
	assert.Equal(t, DefaultTouchInterval, b.interval)
	assert.Equal(t, DefaultFlushInterval, b.flushIn)
}
