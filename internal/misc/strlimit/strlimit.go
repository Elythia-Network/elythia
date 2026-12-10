// Package strlimit cuts strings and string lists to a limit.
package strlimit

// Runes returns the first n runes of s.
func Runes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// UniqueFirst returns items without duplicates, keeping the first
// occurrence, cut to the first n.
func UniqueFirst(items []string, n int) []string {
	out := make([]string, 0, min(len(items), n))
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		if len(out) >= n {
			break
		}
		if _, dup := seen[it]; dup {
			continue
		}
		seen[it] = struct{}{}
		out = append(out, it)
	}
	return out
}
