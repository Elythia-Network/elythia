package processors

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/testutil"
)

type fixedUserIPPruner struct{ n int64 }

func (f fixedUserIPPruner) DeleteLastSeenBefore(time.Time) (int64, error) { return f.n, nil }

type fixedRoleAssignPruner struct{ n int64 }

func (f fixedRoleAssignPruner) DeleteExpired(time.Time) (int64, error) { return f.n, nil }

// fixedCount answers every clean pruner with the same count. 枝ごとに違う数を
// 返して、どの枝の報告が欠けても合計が変わるようにする。
type fixedCount struct{ n int64 }

func (f fixedCount) DeleteOutdatedGames(string) (int64, error)             { return f.n, nil }
func (f fixedCount) DeactivateUnusedSince(time.Time) (int64, error)        { return f.n, nil }
func (f fixedCount) DeleteOlderThan(string) (int64, error)                 { return f.n, nil }
func (f fixedCount) DeleteExpired(time.Time) (int64, error)                { return f.n, nil }
func (f fixedCount) DeleteLastSeenBefore(time.Time) (int64, error)         { return f.n, nil }
func (f fixedCount) PurgeDeletedUserCharts(context.Context) (int64, error) { return f.n, nil }
func (f fixedCount) DeleteCreatedBefore(time.Time) (int64, error)          { return f.n, nil }

type fixedIPLookupLog struct{ n int64 }

func (f fixedIPLookupLog) DeleteOlderThan(time.Time) (int64, error) { return f.n, nil }

type fixedFedCanceler struct{ n int }

func (f fixedFedCanceler) CancelOutdatedFederatedGames(context.Context, string, int) (int, int, error) {
	return 0, f.n, nil
}

type fixedIDGen struct{}

func (fixedIDGen) Generate(time.Time) string { return "id" }

type fixedResender struct {
	n   int
	err error
}

func (f fixedResender) ResendPending(time.Time) (int, error)           { return f.n, f.err }
func (f fixedResender) ScheduleUpcomingResends(time.Time) (int, error) { return 0, nil }

type fixedMutingPruner struct{ owners []string }

func (f fixedMutingPruner) DeleteExpired(time.Time) ([]string, error) { return f.owners, nil }

type fixedOrphanCleaner struct{ remaining int64 }

func (f *fixedOrphanCleaner) DeleteOrphanRemoteUsers(_, batchSize int) (int64, error) {
	n := min(int64(batchSize), f.remaining)
	f.remaining -= n
	return n, nil
}

// 後片付けのジョブは、処理した件数を cron の記録へ報告する (#3050)。0 件でも
// 報告し (「数えたが何もしなかった」)、失敗した回は報告しない。
func TestCleanupProcessors_ReportProcessed(t *testing.T) {
	cases := map[string]struct {
		run  func(ctx context.Context) error
		want *int64
	}{
		"clean adds every pruned table": {
			run: func(ctx context.Context) error {
				return NewCleanProcessor(fixedUserIPPruner{n: 2}, fixedRoleAssignPruner{n: 3}, nil, nil, nil, 0, nil).Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(5)),
		},
		"clean adds every branch": {
			run: func(ctx context.Context) error {
				p := NewCleanProcessor(fixedCount{n: 1}, fixedCount{n: 2}, fixedCount{n: 4}, fixedIDGen{}, fixedCount{n: 8}, time.Hour, fixedCount{n: 16})
				p.SetIPLookupLogPruner(fixedIPLookupLog{n: 32})
				p.SetBubbleVersusRecordPruner(fixedCount{n: 64})
				p.SetFederationInboundIPPruner(fixedCount{n: 128})
				p.SetDeletedUserChartPurger(fixedCount{n: 256})
				p.SetOutdatedFederatedGameCanceler(fixedFedCanceler{n: 512})
				p.SetFederationErrorPruner(fixedCount{n: 1024})
				return p.Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(2047)),
		},
		"clean with nothing to prune": {
			run: func(ctx context.Context) error {
				return NewCleanProcessor(fixedUserIPPruner{}, nil, nil, nil, nil, 0, nil).Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(0)),
		},
		"chunked upload gc": {
			run: func(ctx context.Context) error {
				return NewChunkedUploadGCProcessor(&fakeChunkedReclaimer{n: 4}).Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(4)),
		},
		"chunked upload gc failed": {
			run: func(ctx context.Context) error {
				return NewChunkedUploadGCProcessor(&fakeChunkedReclaimer{err: errors.New("db down")}).Handle(ctx, driver.RawTask{})
			},
		},
		"archive announcements": {
			run: func(ctx context.Context) error {
				return NewArchiveAnnouncementsProcessor(&fakeAnnouncementArchiver{n: 2}).Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(2)),
		},
		"resend quote requests": {
			run: func(ctx context.Context) error {
				return NewResendQuoteRequestsProcessor(fixedResender{n: 1}).Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(1)),
		},
		"check expired mutings": {
			run: func(ctx context.Context) error {
				return NewCheckExpiredMutingsProcessor(fixedMutingPruner{owners: []string{"a", "b"}}, fixedMutingPruner{owners: []string{"c"}}).Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(3)),
		},
		"clean remote notes": {
			run: func(ctx context.Context) error {
				p := NewCleanRemoteNotesProcessor(testutil.NewMockNoteRepository(), testNoteCutoffID, func() CleanRemoteNotesConfig {
					return CleanRemoteNotesConfig{Enabled: true, ExpiryDays: 90, MaxProcessingMinutes: 1}
				})
				return p.Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(0)),
		},
		"orphan user cleanup": {
			run: func(ctx context.Context) error {
				p := NewOrphanUserCleanupProcessor(&fixedOrphanCleaner{remaining: 250}, func() OrphanUserCleanerConfig {
					return OrphanUserCleanerConfig{Enabled: true, GraceDays: 30}
				})
				p.nowSlow = func(time.Duration) {}
				return p.Handle(ctx, driver.RawTask{})
			},
			want: countPtr(int64(250)),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, processed := queue.WithProcessedCount(context.Background())
			err := tc.run(ctx)
			if tc.want == nil {
				require.Error(t, err)
				assert.Nil(t, processed())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, processed(), "件数を報告した")
			assert.Equal(t, *tc.want, *processed())
		})
	}
}

func countPtr(v int64) *int64 { return &v }
