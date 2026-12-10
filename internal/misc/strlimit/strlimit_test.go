package strlimit

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRunes(t *testing.T) {
	assert.Equal(t, "", Runes("abc", 0))
	assert.Equal(t, "ab", Runes("abc", 2))
	assert.Equal(t, "abc", Runes("abc", 3))
	assert.Equal(t, "abc", Runes("abc", 10))
	// 多バイトの文字を途中で切らない。
	assert.Equal(t, "あい", Runes("あいう", 2))
	assert.Equal(t, "😀", Runes("😀😀", 1))
}

func TestUniqueFirst(t *testing.T) {
	assert.Equal(t, []string{}, UniqueFirst(nil, 3))
	assert.Equal(t, []string{"a", "b"}, UniqueFirst([]string{"a", "b", "a"}, 3))
	many := make([]string, 10)
	for i := range many {
		many[i] = fmt.Sprintf("e%d", i)
	}
	assert.Equal(t, many[:4], UniqueFirst(many, 4))
	// 重複を除いてから数える。
	assert.Equal(t, []string{"a", "b", "c"}, UniqueFirst([]string{"a", "a", "b", "a", "c", "d"}, 3))
}
