package server

import (
	"strings"
	"testing"
)

// 配線が無いと、画面では絵文字なのに、連合先へ送る絵文字の情報には入らない (#4604)。
func TestEmojiFinderIsWired(t *testing.T) {
	src := packageSourceWithoutComments(t)
	for _, call := range []string{
		"noteCreateService.SetEmojiFinder(emojiRepo)",
		"userService.SetEmojiFinder(emojiRepo)",
	} {
		if !strings.Contains(src, call) {
			t.Errorf("missing %s", call)
		}
	}
}
