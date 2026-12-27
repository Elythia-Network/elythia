package antenna

import (
	"bytes"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// oneWordRows returns a keyword set of exactly size bytes as KeywordsSize
// counts it, in one row of one word.
func oneWordRows(size int) [][]string {
	return [][]string{{strings.Repeat("a", size-2*entryOverhead)}}
}

// rowsOfSize returns a keyword set of exactly size bytes as KeywordsSize counts
// it, within the caps on the number and the length of the words.
func rowsOfSize(size int) [][]string {
	var rows [][]string
	for size > 0 {
		size -= entryOverhead
		var row []string
		for size > entryOverhead && len(row) < maxKeywordsPerGroup {
			n := min(size-entryOverhead, maxKeywordRunes)
			row = append(row, strings.Repeat("a", n))
			size -= entryOverhead + n
		}
		rows = append(rows, row)
	}
	return rows
}

func TestConditionSize(t *testing.T) {
	assert.Equal(t, 0, KeywordsSize(nil))
	assert.Equal(t, entryOverhead, KeywordsSize([][]string{{}}), "an empty row still counts")
	assert.Equal(t, 2*entryOverhead, KeywordsSize([][]string{{""}}), "an empty word still counts")
	assert.Equal(t, 3*entryOverhead+len("あいb"), KeywordsSize([][]string{{"あい", "b"}}))
	assert.Equal(t, 100, KeywordsSize(oneWordRows(100)))
	for _, d := range []int{0, 1, 50, 100, 101} {
		assert.Equal(t, MaxConditionBytes+d, KeywordsSize(rowsOfSize(MaxConditionBytes+d)))
	}
}

func TestCreate_ConditionSizeLimit(t *testing.T) {
	at, over := rowsOfSize(MaxConditionBytes), rowsOfSize(MaxConditionBytes+1)
	usersAt := []string{strings.Repeat("u", MaxConditionBytes-entryOverhead)}
	usersOver := []string{usersAt[0] + "u"}
	for _, tt := range []struct {
		name string
		in   CreateInput
		want error
	}{
		{"all at the limit", CreateInput{Keywords: at, ExcludeKeywords: at, Users: usersAt}, nil},
		{"keywords over", CreateInput{Keywords: over}, ErrConditionTooLarge},
		{"excludeKeywords over", CreateInput{Keywords: at, ExcludeKeywords: over}, ErrConditionTooLarge},
		{"users over", CreateInput{Keywords: at, Users: usersOver}, ErrConditionTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, repo := newSvc(t)
			tt.in.OwnerID, tt.in.Name, tt.in.Src = "u1", "a", model.AntennaSourceAll
			_, err := svc.Create(tt.in)
			require.ErrorIs(t, err, tt.want)
			assert.Equal(t, tt.want == nil, len(repo.Antennas) == 1)
		})
	}
}

// An antenna stored before the limit existed can be edited and shrunk, but
// not grown.
func TestUpdate_ConditionSizeLimitKeepsStoredValues(t *testing.T) {
	stored := rowsOfSize(MaxConditionBytes + 100)
	shrunk := rowsOfSize(MaxConditionBytes + 50)
	grown := rowsOfSize(MaxConditionBytes + 101)
	usersOf := func(g [][]string) *[]string {
		u := []string{strings.Repeat("u", KeywordsSize(g))}
		return &u
	}
	for _, tt := range []struct {
		name string
		in   UpdateInput
		want error
	}{
		{"unchanged", UpdateInput{Keywords: &stored, ExcludeKeywords: &stored, Users: usersOf(stored)}, nil},
		{"shrunk but still over", UpdateInput{Keywords: &shrunk, ExcludeKeywords: &shrunk, Users: usersOf(shrunk)}, nil},
		{"keywords grown", UpdateInput{Keywords: &grown}, ErrConditionTooLarge},
		{"excludeKeywords grown", UpdateInput{ExcludeKeywords: &grown}, ErrConditionTooLarge},
		{"users grown", UpdateInput{Users: usersOf(grown)}, ErrConditionTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, repo := newSvc(t)
			repo.Antennas["a1"] = makeAntenna(t, "a1", "u1", stored, func(a *model.Antenna) {
				a.ExcludeKeywords = a.Keywords
				a.Users = model.StringArray(*usersOf(stored))
			})
			_, err := svc.Update("u1", "a1", tt.in)
			require.ErrorIs(t, err, tt.want)
		})
	}

	t.Run("a small antenna cannot grow past the limit", func(t *testing.T) {
		svc, repo := newSvc(t)
		repo.Antennas["a1"] = makeAntenna(t, "a1", "u1", [][]string{{"a"}})
		over := rowsOfSize(MaxConditionBytes + 1)
		_, err := svc.Update("u1", "a1", UpdateInput{Keywords: &over})
		require.ErrorIs(t, err, ErrConditionTooLarge)
	})
}

// The caps on the number of conditions are compared one by one with what the
// antenna already stores.
func TestConditionCountLimits(t *testing.T) {
	rows := func(n int) [][]string { return slices.Repeat([][]string{{"a"}}, n) }
	words := func(n int) [][]string { return [][]string{slices.Repeat([]string{"a"}, n)} }
	// 長さはバイトでも UTF-16 でもなく文字で数える。
	runes := func(n int) [][]string { return [][]string{{strings.Repeat("𠮷", n)}} }
	for name, tt := range map[string]struct {
		of    func(int) [][]string
		limit int
	}{"rows": {rows, 100}, "words in a row": {words, 16}, "length of a word": {runes, 128}} {
		assert.False(t, KeywordsExceedLimit(tt.of(tt.limit), nil), name)
		assert.True(t, KeywordsExceedLimit(tt.of(tt.limit+1), nil), name)
		assert.False(t, KeywordsExceedLimit(tt.of(tt.limit+2), tt.of(tt.limit+2)), name)
		assert.False(t, KeywordsExceedLimit(tt.of(tt.limit+1), tt.of(tt.limit+2)), name)
		assert.True(t, KeywordsExceedLimit(tt.of(tt.limit+3), tt.of(tt.limit+2)), name)
	}
	assert.True(t, KeywordsExceedLimit(words(17), rows(200)), "one cap must not lift another")

	users := func(n int) []string { return slices.Repeat([]string{"@a"}, n) }
	assert.False(t, UsersExceedLimit(users(1000), nil))
	assert.True(t, UsersExceedLimit(users(1001), nil))
	assert.False(t, UsersExceedLimit(users(1001), users(1001)))
	assert.True(t, UsersExceedLimit(users(1002), users(1001)))
}

// A stored value over the limit is still matched in full.
func TestMatchNote_OversizedStoredKeywordsStillMatch(t *testing.T) {
	svc, _ := newSvc(t)
	a := makeAntenna(t, "a1", "u1", append(oneWordRows(MaxConditionBytes+1), []string{"needle"}))
	text := "a needle"
	assert.True(t, svc.matchNote(a, &model.Note{UserID: "u2", Text: &text, Visibility: model.NoteVisibilityPublic}, &model.User{ID: "u2"}, nil))
}

func TestKeywordsOf_CompilesOncePerStoredValue(t *testing.T) {
	svc, _ := newSvc(t)
	a := makeAntenna(t, "a1", "u1", [][]string{{"Go", ""}, {""}})
	first := svc.keywordsOf(a)
	assert.Equal(t, [][]string{{"go"}}, first.keywords)

	// 行の複製 (キャッシュの返し方) では作り直さない。
	cp := *a
	assert.Same(t, first, svc.keywordsOf(&cp))

	// 読み直した行は配列が別でも中身が同じなので、解いた結果を使い回す。
	reloaded := *a
	reloaded.Keywords = bytes.Clone(a.Keywords)
	second := svc.keywordsOf(&reloaded)
	assert.Same(t, &first.keywords[0], &second.keywords[0], "an equal value must not be decoded again")
	assert.Same(t, second, svc.keywordsOf(&reloaded), "the new row must become the cached one")

	for name, change := range map[string]func(*model.Antenna){
		"keywords":        func(a *model.Antenna) { a.Keywords = []byte(`[["rust"]]`) },
		"excludeKeywords": func(a *model.Antenna) { a.ExcludeKeywords = []byte(`[["rust"]]`) },
		"caseSensitive":   func(a *model.Antenna) { a.CaseSensitive = true },
	} {
		t.Run(name, func(t *testing.T) {
			before := svc.keywordsOf(a)
			changed := *a
			change(&changed)
			got := svc.keywordsOf(&changed)
			assert.Equal(t, compileKeywords(changed.Keywords, changed.CaseSensitive), got.keywords)
			assert.Equal(t, compileKeywords(changed.ExcludeKeywords, changed.CaseSensitive), got.exclude)
			assert.False(t, assert.ObjectsAreEqual(
				[][][]string{before.keywords, before.exclude}, [][][]string{got.keywords, got.exclude}))
		})
	}
}

// The compiled sets of antennas that are gone do not pile up.
func TestOnNoteCreated_ForgetsRemovedAntennas(t *testing.T) {
	svc, repo := newSvc(t)
	for _, id := range []string{"a1", "a2"} {
		repo.Antennas[id] = makeAntenna(t, id, "u1", [][]string{{"go"}})
	}
	text := "nothing"
	note := &model.Note{ID: "n1", UserID: "u2", Text: &text, Visibility: model.NoteVisibilityPublic}
	svc.OnNoteCreated(note, &model.User{ID: "u2"})
	require.Len(t, svc.keywordCache, 2)
	delete(repo.Antennas, "a1")
	svc.OnNoteCreated(note, &model.User{ID: "u2"})
	require.Len(t, svc.keywordCache, 1)
	assert.Contains(t, svc.keywordCache, "a2")
}

func TestKeywordsOf_Concurrent(t *testing.T) {
	svc, _ := newSvc(t)
	base := makeAntenna(t, "a1", "u1", [][]string{{"Go"}})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				row := *base
				row.Keywords = bytes.Clone(base.Keywords)
				if got := svc.keywordsOf(&row).keywords; len(got) != 1 || got[0][0] != "go" {
					t.Errorf("keywords = %v", got)
				}
				svc.dropStaleKeywords(nil)
			}
		})
	}
	wg.Wait()
}

func TestMatchMemo_KeywordText(t *testing.T) {
	cw, text := "CW", "Body"
	n := &model.Note{CW: &cw, Text: &text}
	for _, memo := range []*matchMemo{nil, newMatchMemo()} {
		assert.Equal(t, "cw body", memo.keywordText(n, false))
		assert.Equal(t, "CW Body", memo.keywordText(n, true))
		assert.Equal(t, "cw body", memo.keywordText(n, false))
	}
}

func BenchmarkKeywordsOf(b *testing.B) {
	rows := make([]byte, 0, MaxConditionBytes)
	rows = append(rows, '[')
	for len(rows) < MaxConditionBytes-16 {
		rows = append(rows, `["keyword"],`...)
	}
	rows = append(rows, `["last"]]`...)
	a := &model.Antenna{ID: "a1", Keywords: rows}
	svc := &Service{}
	b.ReportAllocs()
	for b.Loop() {
		svc.keywordsOf(a)
	}
}
