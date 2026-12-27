package antenna

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/elythia-network/elythia/internal/model"
)

// MaxConditionBytes caps the size of each of an antenna's keywords,
// excludeKeywords and users.
//
// 照合はノート 1 件ごとに全アンテナへ掛かるので、1 つのアンテナの条件の量に
// 上限を置く。本家は件数と 1 語の長さを縛る (下の定数)。それだけだと合計は
// 64KiB を超えうるので、合計にも上限を掛ける。
const MaxConditionBytes = 64 * 1024

// entryOverhead is what one entry (a word, or a row of words) adds to the size
// beside its own bytes. 空の語や空の行だけを並べた値も大きさを持つようにする。
const entryOverhead = 3

// KeywordsSize returns the size of a keyword set as MaxConditionBytes counts it.
func KeywordsSize(groups [][]string) int {
	size := 0
	for _, row := range groups {
		size += entryOverhead + UsersSize(row)
	}
	return size
}

// UsersSize returns the size of a user list as MaxConditionBytes counts it.
func UsersSize(users []string) int {
	size := 0
	for _, u := range users {
		size += entryOverhead + len(u)
	}
	return size
}

// exceedsLimit reports whether a condition of size next must be refused when
// the antenna already stores one of size stored.
//
// **保存済みの大きさまでは通す。** 画面は編集のたびに全項目を送るので、上限だけで
// 弾くと、上限を置く前に作った (本家から引き継いだ) 大きなアンテナの名前も
// 変えられず、条件を減らしていくこともできない。
func exceedsLimit(next, stored int) bool {
	return exceeds(next, stored, MaxConditionBytes)
}

func exceeds(next, stored, limit int) bool {
	return next > limit && next > stored
}

// Upstream's caps on the number of conditions of an antenna.
const (
	maxKeywordGroups    = 100
	maxKeywordsPerGroup = 16
	maxKeywordRunes     = 128
	maxUsers            = 1000
)

// keywordShape is what the caps above are compared with.
type keywordShape struct{ groups, perGroup, runes int }

func shapeOf(groups [][]string) keywordShape {
	shape := keywordShape{groups: len(groups)}
	for _, row := range groups {
		shape.perGroup = max(shape.perGroup, len(row))
		for _, word := range row {
			shape.runes = max(shape.runes, utf8.RuneCountInString(word))
		}
	}
	return shape
}

// KeywordsExceedLimit reports whether next must be refused as the keyword set
// of an antenna that already stores stored. 保存済みの大きさまでは、項目ごとに通す。
func KeywordsExceedLimit(next, stored [][]string) bool {
	n, s := shapeOf(next), shapeOf(stored)
	return exceedsLimit(KeywordsSize(next), KeywordsSize(stored)) ||
		exceeds(n.groups, s.groups, maxKeywordGroups) ||
		exceeds(n.perGroup, s.perGroup, maxKeywordsPerGroup) ||
		exceeds(n.runes, s.runes, maxKeywordRunes)
}

// UsersExceedLimit is KeywordsExceedLimit for a user list.
func UsersExceedLimit(next, stored []string) bool {
	return exceedsLimit(UsersSize(next), UsersSize(stored)) || exceeds(len(next), len(stored), maxUsers)
}

// storedKeywords decodes a stored value. 読めない値は、語が無いのと同じに扱う。
func storedKeywords(raw []byte) [][]string {
	groups, err := decodeKeywords(raw)
	if err != nil {
		return nil
	}
	return groups
}

// compiledKeywords is an antenna's keyword sets ready for matching, with the
// stored values they were built from.
type compiledKeywords struct {
	rawKeywords   []byte
	rawExclude    []byte
	caseSensitive bool
	keywords      [][]string
	exclude       [][]string
}

// keywordsOf returns the compiled keyword sets of a, building them only when
// the stored values changed since the last call.
//
// ノート 1 件ごとに全アンテナで呼ばれるので、保存した JSON をそのたびに解かない。
// アンテナの行と一緒に失効させるのではなく、元の値と比べて使い回す。キャッシュの
// 行は値の配列を共有したまま複製されるので、比較は普段はポインタを見るだけで済む。
func (s *Service) keywordsOf(a *model.Antenna) *compiledKeywords {
	s.keywordMu.RLock()
	cur := s.keywordCache[a.ID]
	s.keywordMu.RUnlock()

	if cur != nil && cur.caseSensitive == a.CaseSensitive &&
		sameBacking(cur.rawKeywords, a.Keywords) && sameBacking(cur.rawExclude, a.ExcludeKeywords) {
		return cur
	}
	next := &compiledKeywords{rawKeywords: a.Keywords, rawExclude: a.ExcludeKeywords, caseSensitive: a.CaseSensitive}
	if cur != nil && cur.caseSensitive == a.CaseSensitive &&
		bytes.Equal(cur.rawKeywords, a.Keywords) && bytes.Equal(cur.rawExclude, a.ExcludeKeywords) {
		// 行が読み直されただけで、中身は同じ。元の値だけを差し替えて、次からの
		// 比較をポインタで済ませる。
		next.keywords, next.exclude = cur.keywords, cur.exclude
	} else {
		next.keywords = compileKeywords(a.Keywords, a.CaseSensitive)
		next.exclude = compileKeywords(a.ExcludeKeywords, a.CaseSensitive)
	}
	s.keywordMu.Lock()
	if s.keywordCache == nil {
		s.keywordCache = map[string]*compiledKeywords{}
	}
	s.keywordCache[a.ID] = next
	s.keywordMu.Unlock()
	return next
}

// dropStaleKeywords forgets the antennas that are no longer in rows. rows must
// have been through keywordsOf, so a larger cache means it holds stale entries.
func (s *Service) dropStaleKeywords(rows []*model.Antenna) {
	s.keywordMu.RLock()
	stale := len(s.keywordCache) > len(rows)
	s.keywordMu.RUnlock()
	if !stale {
		return
	}
	live := make(map[string]struct{}, len(rows))
	for _, a := range rows {
		live[a.ID] = struct{}{}
	}
	s.keywordMu.Lock()
	defer s.keywordMu.Unlock()
	for id := range s.keywordCache {
		if _, ok := live[id]; !ok {
			delete(s.keywordCache, id)
		}
	}
}

// sameBacking reports whether a and b are the same slice of the same array.
func sameBacking(a, b []byte) bool {
	return len(a) == len(b) && unsafe.SliceData(a) == unsafe.SliceData(b)
}

// compileKeywords decodes a stored keyword set, drops its empty entries and
// lower-cases it unless the antenna is case sensitive. 読めない値は、語の指定が
// 無いのと同じに扱う。
func compileKeywords(raw []byte, caseSensitive bool) [][]string {
	groups, err := decodeKeywords(raw)
	if err != nil {
		return nil
	}
	// upstream AntennaService は判定の直前に空文字の要素と空になった行を
	// 落とす (`map(xs => xs.filter(x => x !== '')).filter(xs => xs.length > 0)`)。
	// 保存値は素通しなので、`[[""]]` のような入力は「キーワード指定なし」と
	// 同じ扱いになる。ここで落とさないと空文字が全 note に部分一致して
	// 全件マッチ (keywords) / 全件除外 (excludeKeywords) になる。
	groups = cleanKeywordGroups(groups)
	if !caseSensitive {
		for _, row := range groups {
			for i, kw := range row {
				row[i] = strings.ToLower(kw)
			}
		}
	}
	return groups
}

// matchKeywords evaluates a DNF (Disjunctive Normal Form) keyword set:
// outer is OR, inner is AND. emptyMatches=true なら空セットを「常にマッチ」、
// false なら「常に非マッチ」として扱う (keywords は emptyMatches=true、
// excludeKeywords は emptyMatches=false)。text と groups の大文字小文字は、
// 呼び出し側が揃えておく。
func matchKeywords(text string, groups [][]string, emptyMatches bool) bool {
	if len(groups) == 0 {
		return emptyMatches
	}
	for _, group := range groups {
		matched := true
		for _, kw := range group {
			if !strings.Contains(text, kw) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// cleanKeywordGroups drops empty entries and rows that become empty, mirroring
// upstream AntennaService's clean-up right before matching.
func cleanKeywordGroups(groups [][]string) [][]string {
	out := make([][]string, 0, len(groups))
	for _, row := range groups {
		clean := make([]string, 0, len(row))
		for _, kw := range row {
			if kw != "" {
				clean = append(clean, kw)
			}
		}
		if len(clean) > 0 {
			out = append(out, clean)
		}
	}
	return out
}

// decodeKeywords parses the JSON-encoded DNF keyword groups.
func decodeKeywords(raw []byte) ([][]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var groups [][]string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return nil, err
	}
	return groups, nil
}
