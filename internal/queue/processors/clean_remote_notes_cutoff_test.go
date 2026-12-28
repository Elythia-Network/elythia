package processors

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/testutil"
)

// testNoteCutoffID is the cutoff id function of the default id method.
func testNoteCutoffID(t time.Time) string {
	return testutil.AidxMinID(t)
}

// The id notes expire at is made by the configured id method, for the moment
// the retention period ago.
//
// aidx の形に固定して作ると、ほかの方式の ID はどれもそれより前に並び、
// 保持日数に関係なく全部が期限切れに見える。
func TestCleanRemoteNotes_CutoffFollowsTheIDMethod(t *testing.T) {
	now := time.Date(2026, 12, 25, 3, 4, 5, 0, time.UTC)
	day := 24 * time.Hour
	for _, method := range []string{"aid", "aidx", "meid", "meidg", "objectid", "ulid"} {
		t.Run(method, func(t *testing.T) {
			gen, err := id.NewGenerator(method)
			require.NoError(t, err)
			repo := &pagingNoteRepo{}
			p := NewCleanRemoteNotesProcessor(repo, gen.Generate, func() CleanRemoteNotesConfig {
				return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: 30, MaxProcessingMinutes: 60}
			})
			p.now = func() time.Time { return now }
			require.NoError(t, p.Handle(context.Background(), driver.RawTask{}))

			require.Len(t, repo.cutoffs, 1)
			at, err := gen.ParseTime(repo.cutoffs[0])
			require.NoError(t, err, "the cutoff is an id of the configured method")
			assert.WithinDuration(t, now.Add(-30*day), at, time.Second)
			// その方式で作ったばかりのノートは、期限より後ろに並ぶ。
			assert.Greater(t, gen.Generate(now), repo.cutoffs[0])
			assert.Greater(t, gen.Generate(now.Add(-29*day)), repo.cutoffs[0])
			assert.Less(t, gen.Generate(now.Add(-31*day)), repo.cutoffs[0])
		})
	}
}

// Without a retention period in the settings the cutoff is 90 days ago.
func TestCleanRemoteNotes_CutoffDefaultsTo90Days(t *testing.T) {
	now := time.Date(2026, 12, 25, 3, 4, 5, 0, time.UTC)
	gen, err := id.NewGenerator("meid")
	require.NoError(t, err)
	repo := &pagingNoteRepo{}
	p := NewCleanRemoteNotesProcessor(repo, gen.Generate, func() CleanRemoteNotesConfig {
		return CleanRemoteNotesConfig{Enabled: true}
	})
	p.now = func() time.Time { return now }
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{}))
	require.Len(t, repo.cutoffs, 1)
	at, err := gen.ParseTime(repo.cutoffs[0])
	require.NoError(t, err)
	assert.WithinDuration(t, now.Add(-90*24*time.Hour), at, time.Second)
}

// The cutoff is made again for every batch, from the clock at that batch.
func TestCleanRemoteNotes_CutoffIsRebuiltPerBatch(t *testing.T) {
	roots := make([]string, 0, 250)
	for i := range 250 {
		roots = append(roots, fmt.Sprintf("r%03d", i))
	}
	repo := &pagingNoteRepo{roots: roots}
	var asked []time.Time
	p := NewCleanRemoteNotesProcessor(repo, func(t time.Time) string {
		asked = append(asked, t)
		return "zzzz"
	}, func() CleanRemoteNotesConfig {
		return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: 1, MaxProcessingMinutes: 60}
	})
	base := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	clock := base
	p.now = func() time.Time { return clock }
	repo.onCall = func() { clock = clock.Add(time.Minute) }
	require.NoError(t, p.Handle(context.Background(), driver.RawTask{}))

	require.Equal(t, []string{"zzzz", "zzzz", "zzzz"}, repo.cutoffs)
	// 先頭の 1 回は、保存されたカーソルが期限の内側かを見るためのもの。
	dayAgo := base.Add(-24 * time.Hour)
	for _, at := range asked {
		require.Equal(t, time.UTC, at.Location())
	}
	assert.Equal(t, []time.Time{dayAgo, dayAgo, dayAgo.Add(time.Minute), dayAgo.Add(2 * time.Minute)}, asked)
}

// Whether a run resumes from the stored cursor is decided against the cutoff
// of the configured id method.
func TestCleanRemoteNotes_ResumeIsJudgedByTheIDMethod(t *testing.T) {
	now := time.Date(2026, 12, 25, 3, 4, 5, 0, time.UTC)
	day := 24 * time.Hour
	gen, err := id.NewGenerator("meid")
	require.NoError(t, err)
	run := func(cursor string) []string {
		p := NewCleanRemoteNotesProcessor(&pagingNoteRepo{}, gen.Generate, func() CleanRemoteNotesConfig {
			return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: 30, MaxProcessingMinutes: 60}
		})
		p.now = func() time.Time { return now }
		p.SetCursorStore(&memCursorStore{value: cursor})
		var lines []string
		require.NoError(t, p.Handle(captureJobLog(&lines), driver.RawTask{}))
		return lines
	}
	const end = "No more notes to clean. The next run will start from the beginning."

	older := gen.Generate(now.Add(-31 * day))
	assert.Equal(t, []string{"Resuming from the cursor left by a previous run: " + older, end}, run(older))
	// 期限より新しいカーソルは repository が捨てるので、「再開した」と書かない。
	// aidx の形の期限と比べると、meid の ID はどれも古く見えて、ここで書いてしまう。
	assert.Equal(t, []string{end}, run(gen.Generate(now.Add(-29*day))))
}

// A processor that cannot make a cutoff deletes nothing.
func TestCleanRemoteNotes_NoCutoffDeletesNothing(t *testing.T) {
	cfg := func() CleanRemoteNotesConfig {
		return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: 30, MaxProcessingMinutes: 60}
	}
	t.Run("nil function", func(t *testing.T) {
		repo := &countingNoteRepo{batch: 7}
		p := NewCleanRemoteNotesProcessor(repo, nil, cfg)
		require.NoError(t, p.Handle(context.Background(), driver.RawTask{}))
		assert.Zero(t, repo.calls)
	})
	t.Run("empty id", func(t *testing.T) {
		repo := &countingNoteRepo{batch: 7}
		store := &memCursorStore{value: "r001"}
		// 呼ばれてしまったら、そこで止める (止めないと時間切れまで回り続ける)。
		enabled := true
		repo.onDelete = func(int) { enabled = false }
		cfg := func() CleanRemoteNotesConfig {
			return CleanRemoteNotesConfig{Enabled: enabled, ExpiryDays: 30, MaxProcessingMinutes: 60}
		}
		p := NewCleanRemoteNotesProcessor(repo, func(time.Time) string { return "" }, cfg)
		p.SetCursorStore(store)
		var lines []string
		require.NoError(t, p.Handle(captureJobLog(&lines), driver.RawTask{}))
		assert.Zero(t, repo.calls)
		assert.Empty(t, lines)
		assert.Equal(t, "r001", store.value, "the stored cursor is left as it is")
	})
}

// A retention period too long for time.Duration still puts the cutoff in the
// past: it must not wrap around into the future, where every note would count
// as expired.
func TestCleanRemoteNotes_HugeRetentionPeriodDeletesNothingRecent(t *testing.T) {
	now := time.Date(2026, 12, 25, 3, 4, 5, 0, time.UTC)
	for _, days := range []int{106751, 106752, 200000, 365000, 999999, 9999999} {
		for _, method := range []string{"aidx", "meid", "ulid"} {
			t.Run(fmt.Sprintf("%s/%d", method, days), func(t *testing.T) {
				gen, err := id.NewGenerator(method)
				require.NoError(t, err)
				repo := &pagingNoteRepo{}
				p := NewCleanRemoteNotesProcessor(repo, gen.Generate, func() CleanRemoteNotesConfig {
					return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: days, MaxProcessingMinutes: 60}
				})
				p.now = func() time.Time { return now }
				require.NoError(t, p.Handle(context.Background(), driver.RawTask{}))
				// 生成器が表せる最も古い時刻に丸められる。どのノートも期限より後ろ。
				require.Len(t, repo.cutoffs, 1)
				for _, cutoff := range repo.cutoffs {
					assert.Less(t, cutoff, gen.Generate(now.Add(-100*365*24*time.Hour)))
				}
			})
		}
	}
}

// A cutoff that is not in the past is never handed to the repository.
func TestCleanRemoteNotes_CutoffNotInThePastDeletesNothing(t *testing.T) {
	repo := &countingNoteRepo{batch: 7}
	p := NewCleanRemoteNotesProcessor(repo, testNoteCutoffID, func() CleanRemoteNotesConfig {
		return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: 30, MaxProcessingMinutes: 60}
	})
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	_, ok := p.cutoffAt(now, 0)
	assert.False(t, ok)
	_, ok = p.cutoffAt(now, -5)
	assert.False(t, ok)
	cutoff, ok := p.cutoffAt(now, 1)
	require.True(t, ok)
	assert.Equal(t, testNoteCutoffID(now.Add(-24*time.Hour)), cutoff)
}
