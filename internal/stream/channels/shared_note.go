package channels

import (
	"bytes"
	"sync/atomic"
)

// sharedNoteSlots is how many decoded notes are kept. 同時に配っているノートの数
// (トピックごとに 1 つ) がこれを超えると、超えた分は解析し直すだけ。
const sharedNoteSlots = 16

// sharedNotes keeps the notes decoded last, so the subscribers of a topic share
// one decode of each payload.
//
// **1 つの payload は、購読している接続の数だけ OnRedisEvent に届く。** pubsub は
// 同じ bytes をハンドラへ順に渡すので、最初の接続が解析した結果を残りが使う。
// 鍵は payload の中身なので、無効化は要らない。同じ bytes なら比較はポインタが
// 同じことで終わり、違うノートは長さか先頭の ID で外れる。
var sharedNotes noteDecodeCache

// noteDecodeCache is a ring of decoded payloads. The zero value is ready to
// use. Lookups take no lock.
type noteDecodeCache struct {
	slots [sharedNoteSlots]atomic.Pointer[decodedNote]
	next  atomic.Uint32
}

type decodedNote struct {
	raw []byte
	n   *streamNote
}

// get returns the decoded payload, or nil when it was not kept. The note is
// shared by every connection and must not be modified.
func (c *noteDecodeCache) get(payload []byte) *streamNote {
	for i := range c.slots {
		if d := c.slots[i].Load(); d != nil && bytes.Equal(d.raw, payload) {
			return d.n
		}
	}
	return nil
}

func (c *noteDecodeCache) put(payload []byte, n *streamNote) {
	c.slots[c.next.Add(1)%sharedNoteSlots].Store(&decodedNote{raw: payload, n: n})
}
