// Package keyword provides upstream Misskey TS compatible keyword matching
// used by meta.sensitiveWords / meta.prohibitedWords / role wordmute /
// featured hashtag filters etc.
//
// Mirrors UtilityService.isKeyWordIncluded in misskey-project/misskey:
//
//	keywords.some(filter => {
//	    if (filter matches /^\/(.+)\/(.*)$/) {
//	        return RegExp(pattern, flags).test(text)
//	    } else {
//	        const words = filter.split(' ')
//	        return words.every(word => text.includes(word))
//	    }
//	})
//
// = いずれかの filter にマッチで true。space 区切り filter は AND、`/regex/flags`
// 形式は regexp.MatchString。
package keyword

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// regexpFilterRe matches "/<pattern>/<flags>" — the marker for a regex-style
// filter. We capture pattern and flags separately so we can build a Go
// regexp with the appropriate (?i) etc. prefix.
var regexpFilterRe = regexp.MustCompile(`^/(.+)/(.*)$`)

// IsKeyWordIncluded reports whether `text` matches any filter in `keywords`.
//
// Filter syntax mirrors upstream Misskey TS (UtilityService.isKeyWordIncluded):
//
//   - `/pattern/flags` → regex match (Go regexp; flags `i` / `m` / `s` are
//     converted to `(?i)` / `(?m)` / `(?s)` inline flags. JS-only flags like
//     `g` / `y` are silently dropped since they don't change match semantics.)
//   - otherwise → space-separated words, all of which must appear as
//     substrings in `text` (AND semantics within one filter).
//
// Empty `keywords` or empty `text` returns false (matches upstream early
// return). Malformed regex filters are skipped (= treated as "not matching")
// so admin-side typos don't crash the request — same as upstream's try/catch.
func IsKeyWordIncluded(text string, keywords []string) bool {
	if len(keywords) == 0 || text == "" {
		return false
	}
	for _, filter := range keywords {
		if filter == "" {
			// 空 filter は skip (= 「全部マッチ」の vacuous true を防ぐ)。
			// upstream は split(' ').every で空配列なら true を返すが、空
			// filter は admin UI で意味なしなので mk-go では skip 扱いに
			// 揃える (defensive、test 経路で意図確認)。
			continue
		}
		if m := regexpFilterRe.FindStringSubmatch(filter); m != nil {
			pattern, flags := m[1], m[2]
			if matchRegex(text, pattern, flags) {
				return true
			}
			continue
		}
		// space-separated AND match (= filter "hello world" requires
		// both "hello" AND "world" in text)
		words := strings.Fields(filter)
		if len(words) == 0 {
			continue
		}
		allMatch := true
		for _, w := range words {
			if !strings.Contains(text, w) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true
		}
	}
	return false
}

// matchRegex compiles the given pattern with JS-compatible flag translation
// and returns whether `text` matches. Compile errors result in `false`
// (matches upstream's catch-and-return-false defensive behavior).
//
// Supported flags: i (case-insensitive) / m (multi-line) / s (dot matches
// newline). JS-only flags (g / y / u / d) are ignored because they don't
// affect whether a match exists.
func matchRegex(text, pattern, flags string) bool {
	re := cachedRegex(pattern, flags)
	// 不正な regex は upstream の try/catch と同じく "match しない" 扱い
	return re != nil && re.MatchString(text)
}

// regexCacheMax bounds regexCache. 管理者が設定する語の数より十分に大きい。
const regexCacheMax = 1024

// regexCache keeps the compiled regex filters of IsKeyWordIncluded (nil for a
// malformed one). ノートの作成と受信のたびに同じ filter を判定するので、欄ごとに
// コンパイルし直さない (#4585)。キーは filter の中身そのものなので、設定が
// 変わっても捨てる操作は要らない。
var regexCache = struct {
	sync.RWMutex
	m map[[2]string]*regexp.Regexp
}{m: map[[2]string]*regexp.Regexp{}}

func cachedRegex(pattern, flags string) *regexp.Regexp {
	key := [2]string{pattern, flags}
	regexCache.RLock()
	re, ok := regexCache.m[key]
	regexCache.RUnlock()
	if ok {
		return re
	}
	re, err := compileRegex(pattern, flags)
	if err != nil {
		re = nil
	}
	regexCache.Lock()
	if len(regexCache.m) >= regexCacheMax {
		clear(regexCache.m)
	}
	regexCache.m[key] = re
	regexCache.Unlock()
	return re
}

func compileRegex(pattern, flags string) (*regexp.Regexp, error) {
	var inline strings.Builder
	for _, f := range flags {
		switch f {
		case 'i', 'm', 's':
			inline.WriteRune(f)
		}
	}
	if inline.Len() > 0 {
		pattern = "(?" + inline.String() + ")" + pattern
	}
	return regexp.Compile(pattern)
}

// Matcher is a precompiled filter list with the same semantics as
// IsKeyWordIncluded.
//
// 受信のたびに評価する経路 (連合のルール、#3090) では、filter の読み取りと regex の
// コンパイルを先に済ませておく。
type Matcher struct {
	entries []matcherEntry
}

type matcherEntry struct {
	re    *regexp.Regexp
	words []string
}

// Compile precompiles filters. Unlike IsKeyWordIncluded, a malformed regex
// filter is an error: callers that store filters validate them at write time
// instead of silently never matching. Empty filters are skipped.
func Compile(filters []string) (*Matcher, error) {
	return compile(filters, false)
}

// CompileLenient precompiles filters with exactly the semantics of
// IsKeyWordIncluded: a malformed regex filter never matches instead of being
// an error.
//
// 管理画面で保存済みの値 (meta.sensitiveWords など) を読む側は、1 つの誤った
// filter で判定全体を止めたくない。IsKeyWordIncluded と同じく誤った regex を
// 「一致しない」として飛ばし、多くの文字列を続けて判定するときに filter を
// 1 回だけ読むために使う (#3628)。
func CompileLenient(filters []string) *Matcher {
	m, _ := compile(filters, true)
	return m
}

func compile(filters []string, lenient bool) (*Matcher, error) {
	m := &Matcher{}
	for _, filter := range filters {
		if filter == "" {
			continue
		}
		if sub := regexpFilterRe.FindStringSubmatch(filter); sub != nil {
			re, err := compileRegex(sub[1], sub[2])
			if err != nil {
				if lenient {
					continue
				}
				return nil, fmt.Errorf("keyword: invalid regex %q: %w", filter, err)
			}
			m.entries = append(m.entries, matcherEntry{re: re})
			continue
		}
		words := strings.Fields(filter)
		if len(words) == 0 {
			continue
		}
		m.entries = append(m.entries, matcherEntry{words: words})
	}
	return m, nil
}

// Empty reports whether the matcher has no filters (it never matches).
func (m *Matcher) Empty() bool {
	return m == nil || len(m.entries) == 0
}

// Match reports whether text matches any filter.
func (m *Matcher) Match(text string) bool {
	if m == nil || text == "" {
		return false
	}
	for _, e := range m.entries {
		if e.re != nil {
			if e.re.MatchString(text) {
				return true
			}
			continue
		}
		all := true
		for _, w := range e.words {
			if !strings.Contains(text, w) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}
