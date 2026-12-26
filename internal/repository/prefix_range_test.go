package repository

import (
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestPrefixRange(t *testing.T) {
	last := string(utf8.MaxRune)
	for _, tc := range []struct {
		name, prefix, upper string
		ok                  bool
	}{
		{"ascii", "abc", "abd", true},
		{"like metacharacters are plain characters", "a_", "a`", true},
		{"multibyte", "あ", "ぃ", true},
		{"skips surrogates", "a\uD7FF", "a\uE000", true},
		{"carries over the last code point", "a" + last, "b", true},
		{"only the last code point", last, "", false},
		{"empty", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lower, upper, ok := PrefixRange(tc.prefix)
			assert.Equal(t, tc.prefix, lower)
			assert.Equal(t, tc.upper, upper)
			assert.Equal(t, tc.ok, ok)
		})
	}
}
