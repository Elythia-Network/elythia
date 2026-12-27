package emojicode_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/elythia-network/mfm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/emojicode"
	"github.com/elythia-network/elythia/internal/model"
)

type finder struct {
	known []string
	err   error
	calls [][]model.EmojiKey
}

func (f *finder) FindManyByKeys(keys []model.EmojiKey) ([]*model.Emoji, error) {
	f.calls = append(f.calls, keys)
	if f.err != nil {
		return nil, f.err
	}
	var rows []*model.Emoji
	for _, k := range keys {
		for _, name := range f.known {
			if k.Name == name && k.Host == "" {
				rows = append(rows, &model.Emoji{Name: name})
			}
		}
	}
	return rows, nil
}

func collect(t *testing.T, f emojicode.Finder, text string) []string {
	t.Helper()
	p, err := emojicode.ParserFor(f, text)
	require.NoError(t, err)
	return p.CollectEmojiCodes(text)
}

func TestParserFor(t *testing.T) {
	f := &finder{known: []string{"blob", "cat"}}
	assert.Equal(t, []string{"blob", "other", "cat"}, collect(t, f, ":blob:a :memo:2 :other: :cat:1"))
	require.Len(t, f.calls, 1)
	assert.Equal(t, []model.EmojiKey{{Name: "blob"}, {Name: "memo"}, {Name: "cat"}}, f.calls[0])
}

func TestParserFor_NoLookupWhenNothingIsAsked(t *testing.T) {
	f := &finder{known: []string{"blob"}}
	assert.Equal(t, []string{"blob"}, collect(t, f, ":blob: 12:34:56 key:value:1 :34:a :x:a ::blob:a"))
	assert.Empty(t, f.calls)
}

func TestParserFor_NilFinder(t *testing.T) {
	assert.Equal(t, []string{"cat"}, collect(t, nil, ":blob:a :cat:"))
}

func TestParserFor_LookupFailure(t *testing.T) {
	boom := errors.New("db down")
	_, err := emojicode.ParserFor(&finder{err: boom}, ":blob:a")
	assert.ErrorIs(t, err, boom)
}

// 名前がいくつあっても、引くのは 1 回だけ。
func TestParserFor_OneLookupForManyNames(t *testing.T) {
	f := &finder{}
	var text strings.Builder
	for i := range 300 {
		fmt.Fprintf(&text, " :e%d:a", i)
		f.known = append(f.known, fmt.Sprintf("e%d", i))
	}
	assert.Len(t, collect(t, f, text.String()), 300)
	assert.Len(t, f.calls, 1)
}

// 1 つの parser で、Parse と ParseSimple のどちらで読んでもよい。
func TestParserFor_BothParsers(t *testing.T) {
	text := "`:blob:a`"
	p, err := emojicode.ParserFor(&finder{known: []string{"blob"}}, text)
	require.NoError(t, err)
	assert.Empty(t, p.CollectEmojiCodes(text))
	assert.Equal(t, []string{"blob"}, mfm.ExtractCustomEmojis(p.ParseSimple(text)))

	text = "> a:\n> :blob:a"
	p, err = emojicode.ParserFor(&finder{known: []string{"blob"}}, text)
	require.NoError(t, err)
	assert.Equal(t, []string{"blob"}, p.CollectEmojiCodes(text))
}

// 名前を集めるときに、解析器と違う読み方をして名前を落とすと、あるのに文字になる。
func TestParserFor_CollectsEveryNameTheParserAsks(t *testing.T) {
	names := []string{"ab", "a_", "_b", "1a", "x+"}
	direct := mfm.Parser{HasEmoji: func(name string) bool { return slices.Contains(names, name) }}
	check := func(text string) {
		t.Helper()
		p, err := emojicode.ParserFor(&finder{known: names}, text)
		require.NoError(t, err)
		require.Equal(t, direct.Parse(text), p.Parse(text), "%q", text)
		require.Equal(t, direct.ParseSimple(text), p.ParseSimple(text), "%q", text)
	}
	// 前の名前があるかで、後ろの名前を尋ねるかが変わる
	check(":a_:c_:_b:1")
	// 簡易の読み方では <plain> の中になる
	check("`<plain>` :ab:https://e.example/@alice `</plain>`")
	check("> <plain>\n:ab:a\n</plain>")

	pieces := []string{":ab:", ":a_:", ":_b:", ":1a:", ":x+:", ":no_:", ":c_:", "c", "1", ":", " ", "_", "**", "#t", "@u", "> ", "\n", "[", "](https://a.example)", "https://a.example/", ":https:", "`", "<plain>", "</plain>", "あ"}
	seed := uint32(1)
	next := func(n int) int { seed = seed*1664525 + 1013904223; return int(seed>>16) % n }
	for range 20000 {
		var b strings.Builder
		for range 1 + next(8) {
			b.WriteString(pieces[next(len(pieces))])
		}
		check(b.String())
	}
}

func TestParserOf(t *testing.T) {
	p := emojicode.ParserOf([]string{"blob"})
	assert.Equal(t, []string{"blob"}, p.CollectEmojiCodes(":blob:a :cat:a"))
}
