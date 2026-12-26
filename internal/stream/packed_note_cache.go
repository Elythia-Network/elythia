package stream

import (
	"strconv"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/sync/singleflight"
)

const (
	// packedNoteCacheSize is how many packed notes NotePublisher keeps. 同時に
	// 配っているノートの数より十分に大きければよい。1 件は pack したノートの JSON
	// (ふつうは数 KB)。
	packedNoteCacheSize = 64
	// packedNoteTTL bounds how long a packed note is reused. 1 つのノートの配信は
	// ふつう数秒で終わるので、それより長ければよい。後から同じノートを配る経路が、
	// 古いリアクションの数などを流さないように短くしてある。
	packedNoteTTL = time.Minute
)

// packedNoteCache keeps the serialized body of the notes being fanned out.
// Concurrent callers of one note share one pack, and callers of different
// notes do not wait for each other.
type packedNoteCache struct {
	now func() time.Time

	// mu は gen の確認と lru への格納を 1 つにまとめる。**pack の間は持たない。**
	// pack は DB と Redis を引くので、持ったままだと別のノートの配信まで待たせる。
	mu sync.Mutex
	// gen は捨てるたびに進む。捨てる前に始まった pack の結果を積まず、捨てた後の
	// 呼び出しをその pack に相乗りさせないために使う (#3736)。
	gen     uint64
	lru     *lru.Cache[string, packedNote]
	flights singleflight.Group
}

type packedNote struct {
	body      []byte
	expiresAt time.Time
}

func newPackedNoteCache() *packedNoteCache {
	// 失敗するのは上限が 0 以下のときだけ。
	l, _ := lru.New[string, packedNote](packedNoteCacheSize)
	return &packedNoteCache{now: time.Now, lru: l}
}

// get returns the body kept under key (one version of a note), calling pack when it is not kept. A nil
// body is a failure and is not kept. The returned bytes are shared and must
// not be modified.
func (c *packedNoteCache) get(key string, pack func() []byte) []byte {
	body, gen, ok := c.lookup(key)
	if ok {
		return body
	}
	v, _, _ := c.flights.Do(strconv.FormatUint(gen, 10)+":"+key, func() (any, error) {
		body := pack()
		if body == nil {
			return body, nil
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.gen == gen {
			c.lru.Add(key, packedNote{body: body, expiresAt: c.now().Add(packedNoteTTL)})
		}
		return body, nil
	})
	body, _ = v.([]byte)
	return body
}

// lookup returns the body kept under key, if any, and the current generation.
func (c *packedNoteCache) lookup(key string) (body []byte, gen uint64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.lru.Get(key)
	if !found || !c.now().Before(e.expiresAt) {
		return nil, c.gen, false
	}
	return e.body, c.gen, true
}

// drop forgets every note, including the ones being packed now.
func (c *packedNoteCache) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.lru.Purge()
}
