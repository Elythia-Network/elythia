package chart

import (
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// errReader is an io.Reader that always fails. Used to drive
// newLockToken's fallback branch.
type errReader struct{}

func (errReader) Read(_ []byte) (int, error) {
	return 0, errors.New("forced rand failure")
}

func TestNewLockToken_HappyPath(t *testing.T) {
	got := newLockToken()
	// 16 bytes hex => 32 chars
	if len(got) != 32 {
		t.Fatalf("expected 32-char hex token, got %q (len=%d)", got, len(got))
	}
}

func TestNewLockToken_RandFallback(t *testing.T) {
	old := randReader
	randReader = errReader{}
	defer func() { randReader = old }()

	got := newLockToken()
	// fallback path returns a time-based string with a "." separator.
	if !strings.Contains(got, ".") {
		t.Fatalf("expected fallback time string, got %q", got)
	}
	// Sanity: it must be a parseable date prefix-by-format.
	if len(got) < 21 {
		t.Fatalf("fallback token too short: %q", got)
	}
}

// Sanity check that randReader still satisfies io.Reader after override
// (compile-time only).
var _ io.Reader = randReader

// 使い終えた鍵は残さない。待っている人がいる間は同じmutexを使い続け、同じ鍵に
// 2人が入らない。
func TestMemoryLocker_DropsUnusedKeysAndKeepsExclusion(t *testing.T) {
	l := NewMemoryLocker()
	ctx := context.Background()
	const workers, rounds = 8, 200
	counts := map[string]*int{"a": new(int), "b": new(int)}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range rounds {
				for key, n := range counts {
					release, err := l.Acquire(ctx, key, 0)
					if err != nil {
						t.Error(err)
						return
					}
					v := *n
					runtime.Gosched()
					*n = v + 1
					release()
				}
			}
		})
	}
	wg.Wait()
	for key, n := range counts {
		if *n != workers*rounds {
			t.Errorf("key %q: %d increments survived, want %d", key, *n, workers*rounds)
		}
	}
	if len(l.locks) != 0 {
		t.Errorf("%d keys are left after every lock was released", len(l.locks))
	}
}

// 解放したときに待っている人がいれば、鍵を消さない。
func TestMemoryLocker_KeepsTheKeyWhileSomeoneWaits(t *testing.T) {
	l := NewMemoryLocker()
	release, err := l.Acquire(context.Background(), "a", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan func())
	go func() {
		r, _ := l.Acquire(context.Background(), "a", 0)
		got <- r
	}()
	refs := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		if m := l.locks["a"]; m != nil {
			return m.refs
		}
		return 0
	}
	for deadline := time.Now().Add(5 * time.Second); refs() != 2; {
		if time.Now().After(deadline) {
			t.Fatal("the second caller never waited")
		}
		time.Sleep(time.Millisecond)
	}
	release()
	second := <-got
	if refs() != 1 {
		t.Errorf("refs = %d while the second caller holds the lock, want 1", refs())
	}
	second()
	if refs() != 0 || len(l.locks) != 0 {
		t.Error("the key is left after the last release")
	}
}
