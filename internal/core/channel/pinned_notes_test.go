package channel

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func pinnedIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("n%d", i)
	}
	return out
}

func TestValidPinnedNoteIDs(t *testing.T) {
	assert.True(t, ValidPinnedNoteIDs(nil))
	assert.True(t, ValidPinnedNoteIDs([]string{}))
	assert.True(t, ValidPinnedNoteIDs(pinnedIDs(MaxPinnedNotes)))
	assert.False(t, ValidPinnedNoteIDs(pinnedIDs(MaxPinnedNotes+1)), "more than the limit")
	assert.False(t, ValidPinnedNoteIDs([]string{"a", "b", "a"}), "a duplicate")
}

// Rows saved before the limit are shown as their first MaxPinnedNotes ids,
// without duplicates, in order.
func TestPinnedNoteIDs(t *testing.T) {
	assert.Equal(t, []string{}, PinnedNoteIDs(nil))
	assert.Equal(t, []string{"b", "a", "c"}, PinnedNoteIDs([]string{"b", "a", "b", "c", "a"}))

	stored := append([]string{"x"}, pinnedIDs(MaxPinnedNotes+10)...)
	got := PinnedNoteIDs(stored)
	assert.Len(t, got, MaxPinnedNotes)
	assert.Equal(t, stored[:MaxPinnedNotes], got)

	// 先頭で切ってから重複を除くので、切った後の範囲の重複も消える。
	dup := make([]string, MaxPinnedNotes+5)
	for i := range dup {
		dup[i] = "same"
	}
	assert.Equal(t, []string{"same"}, PinnedNoteIDs(dup))
}
