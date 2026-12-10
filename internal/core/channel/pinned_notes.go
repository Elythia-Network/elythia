package channel

// MaxPinnedNotes is how many notes a channel can pin.
const MaxPinnedNotes = 50

// ValidPinnedNoteIDs reports whether ids can be saved as a channel's pinned
// notes: at most MaxPinnedNotes, without duplicates.
func ValidPinnedNoteIDs(ids []string) bool {
	if len(ids) > MaxPinnedNotes {
		return false
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

// PinnedNoteIDs returns the pinned note ids of a channel to show: the first
// MaxPinnedNotes of stored, without duplicates, in their order.
//
// 上限を入れる前に保存された行は、上限を超えていたり重複していたりする。migration で
// 書き換えずに、読むときに絞る (保存し直せば ValidPinnedNoteIDs を通る形になる)。
func PinnedNoteIDs(stored []string) []string {
	if len(stored) > MaxPinnedNotes {
		stored = stored[:MaxPinnedNotes]
	}
	out := make([]string, 0, len(stored))
	seen := make(map[string]struct{}, len(stored))
	for _, id := range stored {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
