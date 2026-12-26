package repository

import (
	"strings"
	"unicode/utf8"
)

// escapeSQLLikePattern escapes user-supplied input for use inside a SQL LIKE
// pattern. backslash / `%` / `_` の 3 文字を `\` で escape する。
//
// Use case: 「prefix match で 1 文字 wildcard `_` を含む host 名が意図せず
// 他の host にも hit する」みたいな ambiguity を排除する。upstream Misskey TS
// の `misc/sql-like-escape.ts` と同 semantics (#1054)。
//
// 戻り値の文字列は LIKE query の右側で `+ "%"` 等の wildcard 連結と共に使い、
// 必要に応じて `ESCAPE '\'` を SQL 側で明示すること。PostgreSQL 9.1+ では
// default escape character が `\` なので明示は冗長だが、portability のため
// 推奨。
func escapeSQLLikePattern(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	)
	return r.Replace(s)
}

// PrefixRange returns the bounds [lower, upper) that hold exactly the strings
// starting with prefix in byte order. ok is false when there is no upper bound
// (an empty prefix, or one made only of the last code point).
//
// UTF-8 はバイト順とコードポイント順が一致するので、最後の文字を 1 つ進めれば
// 上端になる。PostgreSQL へ渡すので、サロゲートの範囲は飛ばす。
func PrefixRange(prefix string) (lower, upper string, ok bool) {
	runes := []rune(prefix)
	for i := len(runes) - 1; i >= 0; i-- {
		if runes[i] == utf8.MaxRune {
			continue
		}
		next := runes[i] + 1
		if next == 0xD800 {
			next = 0xE000
		}
		return prefix, string(runes[:i]) + string(next), true
	}
	return prefix, "", false
}
