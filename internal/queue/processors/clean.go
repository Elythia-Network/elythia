package processors

import (
	"context"
	"log/slog"
	"time"

	"github.com/elythia-network/elythia/internal/core/bubbleversus"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	coreinstance "github.com/elythia-network/elythia/internal/core/instance"
	"github.com/elythia-network/elythia/internal/core/iplog"
	"github.com/elythia-network/elythia/internal/core/iplookuplog"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

// Narrow interfaces the daily clean job depends on. Each is satisfied by the
// corresponding repository; a nil dependency makes that sub-task a no-op so
// callers can wire a partial subset.
type (
	// UserIPPruner removes old user_ip rows (repository.UserIPRepository).
	//
	// **基準は最終観測 (#3103)。** `createdAt` は初回観測なので、それを基準に
	// 刈ると「初めて見たのは 1 年前だが今も使っている IP」まで消える。
	UserIPPruner interface {
		DeleteLastSeenBefore(t time.Time) (int64, error)
	}
	// RoleAssignmentPruner removes expired role_assignment rows
	// (repository.RoleAssignmentRepository).
	RoleAssignmentPruner interface {
		DeleteExpired(now time.Time) (int64, error)
	}
	// OutdatedGamePruner removes abandoned reversi games
	// (repository.ReversiRepository).
	OutdatedGamePruner interface {
		DeleteOutdatedGames(thresholdID string) (int64, error)
	}
	// OutdatedFederatedGameCanceler removes abandoned reversi games that have
	// a remote player and tells the remote side (core/reversi.Service, #3956).
	OutdatedFederatedGameCanceler interface {
		CancelOutdatedFederatedGames(ctx context.Context, thresholdID string, limit int) (listed, removed int, err error)
	}
	// CleanIDGenerator generates the reversi threshold id (misc/id.Generator).
	CleanIDGenerator interface {
		Generate(t time.Time) string
	}
	// AntennaDeactivator deactivates antennas unused since a cutoff
	// (repository.AntennaRepository).
	AntennaDeactivator interface {
		DeactivateUnusedSince(cutoff time.Time) (int64, error)
	}
	// PendingSignupPruner removes expired user_pending rows
	// (repository.UserPendingRepository).
	PendingSignupPruner interface {
		DeleteOlderThan(thresholdID string) (int64, error)
	}
	// IPLookupLogPruner removes old ip_lookup_log rows
	// (repository.IPLookupLogRepository).
	//
	// **保持期間が要る理由は記録の中身** — 照会に使った IP が入るので、永久に
	// 残すと `moderation_log` に IP を書くのと変わらなくなる (#3106)。
	IPLookupLogPruner interface {
		DeleteOlderThan(t time.Time) (int64, error)
	}
	// BubbleVersusRecordPruner removes old bubble game versus records
	// (repository.BubbleVersusRepository, #3232).
	BubbleVersusRecordPruner interface {
		DeleteExpired(cutoff time.Time) (int64, error)
	}
	// FederationInboundIPPruner removes the recorded source IPs of remote
	// servers not seen within the retention
	// (repository.FederationInboundIPRepository, #4339).
	FederationInboundIPPruner interface {
		DeleteLastSeenBefore(t time.Time) (int64, error)
	}
	// FederationErrorPruner removes the recorded federation failures older
	// than the retention (repository.FederationErrorRepository, #4419).
	FederationErrorPruner interface {
		DeleteCreatedBefore(t time.Time) (int64, error)
	}
	// DeletedUserChartPurger removes the per-user chart rows of deleted users
	// (repository.DeletedUserChartPurger, #4335).
	DeletedUserChartPurger interface {
		PurgeDeletedUserCharts(ctx context.Context) (int64, error)
	}
)

const (
	// userIPRetention は user_ip 行を保持する期間。**定義は `core/iplog` に 1 つ**
	// — 検索 (#3104) が「この期間より前の接続は残っていない」と画面に出す根拠と
	// 同じ値でなければ、画面が嘘をつく。
	userIPRetention = iplog.Retention
	// ipLookupLogRetention は IP 照会の監査記録を残す期間。**定義は
	// `core/iplookuplog` に 1 つ** — 保持期間を読み手に説明する側と刈る側が
	// 違う値だと、画面や doc が嘘をつく (#3106)。
	ipLookupLogRetention = iplookuplog.Retention
	// bubbleVersusRecordRetention は対戦の記録を残す期間。**定義は
	// `core/bubbleversus` に 1 つ** (理由は ipLookupLogRetention と同じ)。
	bubbleVersusRecordRetention = bubbleversus.RecordRetention
	// federationInboundIPRetention は連合の配送元の IP を残す期間。**定義は
	// `core/instance` に 1 つ** (理由は ipLookupLogRetention と同じ、#4339)。
	federationInboundIPRetention = coreinstance.InboundIPRetention
	// federationErrorRetention は連合の失敗の記録を残す期間。**定義は
	// `core/federrlog` に 1 つ** (理由は ipLookupLogRetention と同じ、#4419)。
	federationErrorRetention = federrlog.Retention
	// reversiOutdatedAfter は開始されないまま放置された reversi game を outdated
	// と見なす猶予。upstream cleanOutdatedGames は now-10min の id を閾値にする。
	reversiOutdatedAfter = 10 * time.Minute
	// reversiFederatedCancelBatchは、相手がリモートの対局を1回に読んで知らせる
	// 件数(#3956)。他の掃除のbatch(100〜200)に合わせる。
	reversiFederatedCancelBatch = 100
	// reversiFederatedCancelMaxBatchesは1回の掃除で回すbatchの上限(#3956)。
	//
	// **知らせるのは1日あたり最大1000件。** 1件ごとに配送のjobを1つ積む
	// (DeliverToUser)。招待は同じ相手からの重複を受けない(FindPendingInvitation)
	// ので、通常の運用で1日に1000対局の連合の招待が放置されることは無い。上限を
	// 超えるのは招待を大量に流し込まれたときで、そのとき全件に送り返すと、こちらが
	// 相手のサーバー群へ配送を大量に積むことになる。超えた分は後の一括削除で、これ
	// までどおり知らせずに消す。翌日まで残しても、相手との対応(FederationIDTTLの
	// 25時間で切れる)が先に切れて知らせられなくなるので、残す得は無い。
	reversiFederatedCancelMaxBatches = 10
	// pendingSignupRetention は期限切れ `user_pending` 行を残す猶予 (#3037)。
	//
	// **`signup.PendingSignupTTL` (30 分) より十分長くする。** 掃除は日次なので
	// 厳密さは要らず、短くしても得は無い一方、短すぎると「昇格できるはずの行を
	// 掃除が先に消す」競合が生まれる。
	//
	// **upstream に対応する cron は無い** (`CleanProcessorService` は
	// `user_pending` を見ない) mk-go 独自の追加。`PromotePending` は期限切れを
	// 拒否するだけで行を消さないので、放置された登録の**メールアドレスと
	// パスワードハッシュ**が無期限に貯まっていた。
	pendingSignupRetention = 24 * time.Hour
)

// CleanProcessor implements the upstream generic `clean` systemQueue cron
// (`0 0 * * *`, #1563): (1) prune user_ip older than 90 days, (2) delete
// expired role assignments, (3) delete not-yet-started reversi games older
// than ~10 minutes, (4) deactivate antennas unused for longer than
// antennaThreshold (#1604; relies on antenna.lastUsedAt being bumped on
// read/update so active antennas are not wrongly deactivated).
type CleanProcessor struct {
	userIP           UserIPPruner
	roleAssign       RoleAssignmentPruner
	reversi          OutdatedGamePruner
	reversiFed       OutdatedFederatedGameCanceler
	idGen            CleanIDGenerator
	antenna          AntennaDeactivator
	antennaThreshold time.Duration
	pending          PendingSignupPruner
	ipLookupLog      IPLookupLogPruner
	bubbleVersus     BubbleVersusRecordPruner
	userCharts       DeletedUserChartPurger
	inboundIP        FederationInboundIPPruner
	federationErrors FederationErrorPruner
}

// SetIPLookupLogPruner wires the IP lookup audit retention (#3106).
//
// **コンストラクタの引数にしない。** 既に 7 つあり、位置引数を増やすと全呼び出し元と
// テストを触ることになる。nil なら sub-task は no-op。
func (p *CleanProcessor) SetIPLookupLogPruner(pr IPLookupLogPruner) { p.ipLookupLog = pr }

// SetBubbleVersusRecordPruner wires the bubble game versus record retention
// (#3232). Like SetIPLookupLogPruner it is a setter so the constructor does not
// grow; nil makes the sub-task a no-op.
func (p *CleanProcessor) SetBubbleVersusRecordPruner(pr BubbleVersusRecordPruner) {
	p.bubbleVersus = pr
}

// SetFederationInboundIPPruner wires the retention of the recorded source IPs
// of remote servers (#4339). nil makes the sub-task a no-op.
func (p *CleanProcessor) SetFederationInboundIPPruner(pr FederationInboundIPPruner) {
	p.inboundIP = pr
}

// SetFederationErrorPruner wires the retention of the recorded federation
// failures (#4419). nil makes the sub-task a no-op.
func (p *CleanProcessor) SetFederationErrorPruner(pr FederationErrorPruner) {
	p.federationErrors = pr
}

// SetDeletedUserChartPurger wires the removal of the per-user chart rows of
// deleted users (#4335). Like the other setters it keeps the constructor from
// growing; nil makes the sub-task a no-op.
func (p *CleanProcessor) SetDeletedUserChartPurger(pr DeletedUserChartPurger) {
	p.userCharts = pr
}

// SetOutdatedFederatedGameCanceler wires the notification of the remote side
// for abandoned federated reversi games (#3956). Like the other setters it
// keeps the constructor from growing; nil keeps the old behavior of removing
// those rows without telling anyone.
func (p *CleanProcessor) SetOutdatedFederatedGameCanceler(c OutdatedFederatedGameCanceler) {
	p.reversiFed = c
}

// NewCleanProcessor constructs the processor. Any nil dependency disables its
// sub-task (no-op) rather than panicking. antennaThreshold <= 0 also disables
// the antenna deactivate sub-task (matching upstream's `> 0` guard).
func NewCleanProcessor(userIP UserIPPruner, roleAssign RoleAssignmentPruner, reversi OutdatedGamePruner, idGen CleanIDGenerator, antenna AntennaDeactivator, antennaThreshold time.Duration, pending PendingSignupPruner) *CleanProcessor {
	return &CleanProcessor{
		userIP:           userIP,
		roleAssign:       roleAssign,
		reversi:          reversi,
		idGen:            idGen,
		antenna:          antenna,
		antennaThreshold: antennaThreshold,
		pending:          pending,
	}
}

// Handle implements the driver handler contract. Each sub-task logs and
// swallows its own error so one failure does not abort the others; the job is
// always reported as success (MaxRetry(0)).
func (p *CleanProcessor) Handle(ctx context.Context, _ driver.Task) error {
	now := time.Now()

	if p.userIP != nil {
		if n, err := p.userIP.DeleteLastSeenBefore(now.Add(-userIPRetention)); err != nil {
			slog.Warn("clean: prune user_ip failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: pruned user_ip", "count", n)
		}
	}

	if p.roleAssign != nil {
		if n, err := p.roleAssign.DeleteExpired(now); err != nil {
			slog.Warn("clean: delete expired role assignments failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: deleted expired role assignments", "count", n)
		}
	}

	if p.reversi != nil && p.idGen != nil {
		threshold := p.idGen.Generate(now.Add(-reversiOutdatedAfter))
		// 相手がリモートの対局は、一括で消す前に1件ずつ消して相手に知らせる(#3956)。
		// 残りは下の一括削除が消すので、ここで失敗しても掃除は止めない。
		p.cancelOutdatedFederatedGames(ctx, threshold)
		if n, err := p.reversi.DeleteOutdatedGames(threshold); err != nil {
			slog.Warn("clean: delete outdated reversi games failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: deleted outdated reversi games", "count", n)
		}
	}

	if p.ipLookupLog != nil {
		if n, err := p.ipLookupLog.DeleteOlderThan(now.Add(-ipLookupLogRetention)); err != nil {
			slog.Warn("clean: prune ip lookup log failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: pruned ip lookup log", "count", n)
		}
	}

	if p.bubbleVersus != nil {
		if n, err := p.bubbleVersus.DeleteExpired(now.Add(-bubbleVersusRecordRetention)); err != nil {
			slog.Warn("clean: prune bubble game versus records failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: pruned bubble game versus records", "count", n)
		}
	}

	if p.inboundIP != nil {
		if n, err := p.inboundIP.DeleteLastSeenBefore(now.Add(-federationInboundIPRetention)); err != nil {
			slog.Warn("clean: prune federation inbound IPs failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: pruned federation inbound IPs", "count", n)
		}
	}

	if p.federationErrors != nil {
		if n, err := p.federationErrors.DeleteCreatedBefore(now.Add(-federationErrorRetention)); err != nil {
			slog.Warn("clean: prune federation errors failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: pruned federation errors", "count", n)
		}
	}

	if p.userCharts != nil {
		// 失敗した表があっても、他の表で消せた分は数に入る (エラーと一緒に返る)。
		n, err := p.userCharts.PurgeDeletedUserCharts(ctx)
		if err != nil {
			slog.Warn("clean: purge per-user charts of deleted users failed", "err", err)
		}
		if counted(ctx, n) {
			slog.Info("clean: purged per-user charts of deleted users", "count", n)
		}
	}

	if p.pending != nil && p.idGen != nil {
		threshold := p.idGen.Generate(now.Add(-pendingSignupRetention))
		if n, err := p.pending.DeleteOlderThan(threshold); err != nil {
			slog.Warn("clean: delete expired pending signups failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: deleted expired pending signups", "count", n)
		}
	}

	if p.antenna != nil && p.antennaThreshold > 0 {
		if n, err := p.antenna.DeactivateUnusedSince(now.Add(-p.antennaThreshold)); err != nil {
			slog.Warn("clean: deactivate unused antennas failed", "err", err)
		} else if counted(ctx, n) {
			slog.Info("clean: deactivated unused antennas", "count", n)
		}
	}

	return nil
}

// cancelOutdatedFederatedGames removes the abandoned games that have a remote
// player in batches, telling the remote side, up to the per-run cap (#3956).
func (p *CleanProcessor) cancelOutdatedFederatedGames(ctx context.Context, threshold string) {
	if p.reversiFed == nil {
		return
	}
	total := 0
	defer func() {
		if counted(ctx, total) {
			slog.Info("clean: canceled outdated federated reversi games", "count", total)
		}
	}()
	for range reversiFederatedCancelMaxBatches {
		listed, removed, err := p.reversiFed.CancelOutdatedFederatedGames(ctx, threshold, reversiFederatedCancelBatch)
		total += removed
		if err != nil {
			slog.Warn("clean: cancel outdated federated reversi games failed", "err", err)
			return
		}
		if listed < reversiFederatedCancelBatch {
			return
		}
	}
	slog.Warn("clean: reached the cap of notified outdated federated reversi games; any rest is removed without notice",
		"notified", total)
}
