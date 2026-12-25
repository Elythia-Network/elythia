package notes

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// ----------------------------------------------------------------------------
// timeline JSON cache (flag-gated via enableTimelineCache / MK_ENABLETIMELINECACHE).
//
// timeline read hot path の driver 層最適化 (Joins / raw scan / pgx native) は
// 全滅した。本 cache は driver ではなく上位で、first-page (cursor 無し) の最終
// JSON レスポンスを per-viewer + per-param で短 TTL (default 3s、config 可変)
// キャッシュし、hit 時に DB hydration + entity packing + JSON encode を丸ごと
// スキップする。
//
// 設計上の割り切り:
//   - first-page のみ (cursor 付き無限スクロールは hit 率低く対象外、メモリ有界化)。
//   - per-viewer key (packMany は myReaction 等 viewer 固有 field を詰めるため)。
//   - TTL 3s の staleness は許容する。frontend は新着を WebSocket stream で前置き
//     するので REST の数秒遅延はほぼマスクされる。
// ----------------------------------------------------------------------------

type timelineCacheEntry struct {
	body      []byte
	expiresAt time.Time
}

// TimelineJSONCache is a bounded in-memory TTL cache of marshaled timeline
// responses. 単一 process 内のみ (multi-process では process ごとに別 cache だが
// 応答の正しさは保たれる)。
type TimelineJSONCache struct {
	mu         sync.Mutex
	m          map[string]timelineCacheEntry
	ttl        time.Duration
	maxEntries int
	// maxBytes は応答の本文の合計の上限。応答は 1 件で数十〜数百 KB になるので、
	// 件数の上限だけではメモリの量が決まらない (#4557)。
	maxBytes int
	bytes    int
	// expiry は積んだ順のキー。TTL は全部同じなので、期限の順にもなっている。
	expiry []timelineCacheExpiry
	// gen は DropLocal で進める世代の番号 (#3736)。応答はロックの外で組み立てる
	// ので、捨てる前に組み立て始めた応答を、捨てた後に積まないために使う。
	gen uint64
}

// timelineCacheExpiry is one stored entry in the order of expiry.
type timelineCacheExpiry struct {
	key string
	at  time.Time
}

// timelineCacheMaxBytes is the default TimelineJSONCache.maxBytes.
//
// TTL (既定 3 秒) の間に積まれた分だけが残るので、100 KB の応答なら、3 秒に 1,300 人が
// 1 ページ目を読むところまで入る。超えた分は積まずに毎回組み立てる。
const timelineCacheMaxBytes = 128 << 20

func newTimelineJSONCache(ttl time.Duration) *TimelineJSONCache {
	return &TimelineJSONCache{
		m:          make(map[string]timelineCacheEntry),
		ttl:        ttl,
		maxEntries: 50000,
		maxBytes:   timelineCacheMaxBytes,
	}
}

// get returns the cached body if present and unexpired. 期限切れ entry は、この
// キーのものに限らずここで捨てる。
func (c *TimelineJSONCache) get(key string, now time.Time) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropExpired(now)
	e, ok := c.m[key]
	if !ok || now.After(e.expiresAt) {
		return nil, false
	}
	return e.body, true
}

// dropExpired removes the entries that have expired by now. The caller holds
// mu.
//
// 期限の順に先頭から見て、期限内のものに当たったら止まる。積んだ数だけ捨てれば
// 終わるので、呼ぶたびに全体を走査しない。
func (c *TimelineJSONCache) dropExpired(now time.Time) {
	n := 0
	for ; n < len(c.expiry) && now.After(c.expiry[n].at); n++ {
		// 同じキーに積み直した後の entry は、後ろに自分の行を持つ。
		if e, ok := c.m[c.expiry[n].key]; ok && now.After(e.expiresAt) {
			c.remove(c.expiry[n].key, e)
		}
		c.expiry[n] = timelineCacheExpiry{}
	}
	c.expiry = c.expiry[n:]
}

func (c *TimelineJSONCache) remove(key string, e timelineCacheEntry) {
	c.bytes -= len(e.body)
	delete(c.m, key)
}

// generation returns the current drop generation. 組み立てを始める前に読み、
// set に渡す。
func (c *TimelineJSONCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// DropLocal drops every cached response held by this process (#3736). Other
// processes are not told.
func (c *TimelineJSONCache) DropLocal() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	clear(c.m)
	c.bytes, c.expiry = 0, nil
}

// set stores body under key with the configured TTL, unless the cache was
// dropped after gen was read. 期限切れを捨てても件数か合計の大きさの上限を超えるなら、
// 今回は cache しない (= bounded、メモリ無制限増加を防ぐ)。
func (c *TimelineJSONCache) set(gen uint64, key string, body []byte, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return
	}
	c.dropExpired(now)
	if old, ok := c.m[key]; ok {
		c.remove(key, old)
	}
	if len(c.expiry) >= c.maxEntries || c.bytes+len(body) > c.maxBytes {
		return
	}
	at := now.Add(c.ttl)
	c.m[key] = timelineCacheEntry{body: body, expiresAt: at}
	c.bytes += len(body)
	c.expiry = append(c.expiry, timelineCacheExpiry{key: key, at: at})
}

// timelineCacheKey builds a cache key from everything that affects the output
// for a first-page request. cursor (sinceId/untilId) は first-page では空なので
// 含めない。出力に影響する param を取り落とすと別 viewer/別条件の応答を誤配する
// ため、TimelineRequest の出力影響 field を全て織り込む。
func timelineCacheKey(kind, viewerID string, req TimelineRequest) string {
	return strings.Join([]string{
		kind,
		viewerID,
		strconv.Itoa(int(*req.Limit)),
		boolKey(req.WithFiles),
		ptrBoolKey(req.WithRenotes),
		ptrBoolKey(req.WithReplies),
		ptrBoolKey(req.IncludeMyRenotes),
		ptrBoolKey(req.IncludeRenotedMyNotes),
		ptrBoolKey(req.IncludeLocalRenotes),
		boolKey(req.AllowPartial),
	}, "|")
}

func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// ptrBoolKey distinguishes nil / true / false (nil は upstream default 解釈で
// 出力が変わるため別 key にする)。
func ptrBoolKey(b *bool) string {
	if b == nil {
		return "n"
	}
	if *b {
		return "1"
	}
	return "0"
}
