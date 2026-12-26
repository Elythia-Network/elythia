package federation

import (
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// publicTotalsTTL is how long federation/stats and v1/instance/peers reuse what
// they read from the whole table (#4584). どちらも認証なしで呼べて、表の全体を読む。
const publicTotalsTTL = time.Minute

// timedValue keeps one value for publicTotalsTTL and reads it once however many
// requests need it at the same time. The zero value is ready to use.
type timedValue[T any] struct {
	mu      sync.Mutex
	val     T
	expires time.Time
	// gen は drop で進める世代の番号。読むのは mu の外なので、捨てる前に読み始めた
	// 値を、捨てた後に積まないために使う。
	gen uint64
	sf  singleflight.Group
}

// get returns the kept value, or reads it with load. A failed read is not kept.
func (v *timedValue[T]) get(now func() time.Time, load func() (T, error)) (T, error) {
	v.mu.Lock()
	if now().Before(v.expires) {
		defer v.mu.Unlock()
		return v.val, nil
	}
	gen := v.gen
	v.mu.Unlock()

	// 鍵に世代の番号を含め、捨てた後の呼び出しが、捨てる前の読み込みに相乗り
	// しないようにする。
	got, err, _ := v.sf.Do(strconv.FormatUint(gen, 10), func() (any, error) {
		val, err := load()
		if err != nil {
			return val, err
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.gen == gen {
			v.val, v.expires = val, now().Add(publicTotalsTTL)
		}
		return val, nil
	})
	return got.(T), err
}

// drop forgets the kept value.
func (v *timedValue[T]) drop() {
	v.mu.Lock()
	defer v.mu.Unlock()
	var zero T
	v.gen++
	v.val, v.expires = zero, time.Time{}
}
