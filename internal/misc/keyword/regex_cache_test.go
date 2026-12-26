package keyword

import (
	"strconv"
	"testing"
)

// The regex of a filter is compiled once, and a malformed one is remembered.
func TestIsKeyWordIncluded_CompilesARegexOnce(t *testing.T) {
	t.Cleanup(func() { clear(regexCache.m) })
	clear(regexCache.m)
	filters := []string{"/(broken/", "/FO+/i"}
	for range 3 {
		if !IsKeyWordIncluded("a foo b", filters) {
			t.Fatal("the filter must match")
		}
	}
	if len(regexCache.m) != 2 {
		t.Fatalf("cached %d filters, want 2", len(regexCache.m))
	}
	if first := cachedRegex("FO+", "i"); first == nil || first != cachedRegex("FO+", "i") {
		t.Fatal("the compiled filter must be reused")
	}
	if re, ok := regexCache.m[[2]string{"(broken", ""}]; !ok || re != nil {
		t.Fatal("a malformed filter must be remembered as never matching")
	}
	// 旗だけが違う filter を取り違えない。
	if IsKeyWordIncluded("a foo b", []string{"/FO+/"}) {
		t.Fatal("the flags are part of the filter")
	}
}

func TestRegexCache_IsBounded(t *testing.T) {
	t.Cleanup(func() { clear(regexCache.m) })
	for i := range regexCacheMax + 10 {
		cachedRegex("p"+strconv.Itoa(i), "")
	}
	if n := len(regexCache.m); n > regexCacheMax {
		t.Fatalf("cached %d filters, want at most %d", n, regexCacheMax)
	}
}
