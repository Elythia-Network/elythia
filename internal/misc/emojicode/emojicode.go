// Package emojicode gives the MFM parser that knows which local custom emoji
// exist, so that `:blob:abc` is read as the emoji it names (#4604).
package emojicode

import (
	"slices"
	"strings"

	"github.com/elythia-network/mfm"

	"github.com/elythia-network/elythia/internal/model"
)

// Finder looks up emoji rows by (name, host).
type Finder interface {
	FindManyByKeys(keys []model.EmojiKey) ([]*model.Emoji, error)
}

// ParserFor returns the parser that reads a local custom emoji directly
// followed by an ASCII letter or digit as an emoji in the given texts. It is
// meant only for those texts: another one may name an emoji that was not looked
// up, which the parser reads as text. A nil finder gives the zero Parser.
//
// 解析器は名前を 1 つずつ尋ねるので、そのまま DB に渡すと、長い本文で問い合わせが
// 名前の数だけ走る。先に名前を集め、まとめて引く。無ければ (ほとんどの本文) DB を
// 引かない。
func ParserFor(finder Finder, texts ...string) (mfm.Parser, error) {
	if finder == nil {
		return mfm.Parser{}, nil
	}
	var keys []model.EmojiKey
	known := map[string]bool{}
	for _, text := range texts {
		eachCandidate(text, func(name string) {
			if _, seen := known[name]; !seen {
				known[name] = false
				keys = append(keys, model.EmojiKey{Name: name})
			}
		})
	}
	if len(keys) == 0 {
		return mfm.Parser{}, nil
	}
	rows, err := finder.FindManyByKeys(keys)
	if err != nil {
		return mfm.Parser{}, err
	}
	for _, row := range rows {
		known[row.Name] = true
	}
	return mfm.Parser{HasEmoji: func(name string) bool { return known[name] }}, nil
}

// ParserOf returns the parser that reads the given custom emoji as emoji even
// directly before an ASCII letter or digit. It is for a text whose names were
// stored when it was written.
func ParserOf(names []string) mfm.Parser {
	return mfm.Parser{HasEmoji: func(name string) bool { return slices.Contains(names, name) }}
}

// eachCandidate calls visit with every name in text that a parser may ask
// about, whatever the parser reads the text around it as.
//
// 解析器に 1 度読ませて尋ねられた名前を集めると足りない。名前があるかの答えで、その後ろの
// 読み方が変わる (`:a_:c_:_b:1` の `_b` は、`a_` があるときだけ尋ねられる) ため。
// コードや URL の中の名前も拾うが、余分に引くだけで結果は変わらない。
func eachCandidate(text string, visit func(name string)) {
	open := strings.IndexByte(text, ':')
	for open >= 0 {
		n := strings.IndexByte(text[open+1:], ':')
		if n < 0 {
			return
		}
		end := open + 1 + n
		if end+1 < len(text) && isAlnum(text[end+1]) &&
			(open == 0 || text[open-1] != ':' && !isAlnum(text[open-1])) &&
			isLookupName(text[open+1:end]) {
			visit(text[open+1 : end])
		}
		open = end
	}
}

// isLookupName reports whether name is an emoji name of two or more
// characters that is not made of digits only.
func isLookupName(name string) bool {
	digits := true
	for i := range len(name) {
		c := name[i]
		if !isAlnum(c) && c != '_' && c != '+' && c != '-' {
			return false
		}
		digits = digits && '0' <= c && c <= '9'
	}
	return len(name) >= 2 && !digits
}

func isAlnum(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
