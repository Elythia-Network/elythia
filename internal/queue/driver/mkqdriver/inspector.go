package mkqdriver

import (
	"context"
	"errors"
	"fmt"

	"github.com/elythia-network/mkq"
	"github.com/redis/go-redis/v9"

	"github.com/elythia-network/elythia/internal/queue/driver"
)

// Inspector implements driver.Inspector over the per-queue API
// surface mkq exposes (Counts / ListJobs / Get / RemoveJob /
// PromoteJob / RetryJob).
//
// State strings returned in TaskSummary are the BullMQ bucket names
// ("wait", "active", "delayed", "prioritized", "completed", "failed",
// "paused") — this keeps the bull-board / Misskey admin UI rendering
// correct without an extra translation.
type Inspector struct {
	driver *Driver
}

// Queues returns the queues mk-go manages (Define'd at driver construction),
// in configured order. We intentionally do NOT return mkq's shared Redis queue
// registry (SMEMBERS {prefix}:queues): on a drop-in over an existing Misskey TS
// instance that registry also carries the upstream BullMQ queue names
// (system / endedPollNotification / postScheduledNote / db / relationship 等)
// which mk-go never processes, so listing them would only fill the admin
// dashboard with permanently-zero dead queues (#1393)。
func (i *Inspector) Queues() ([]string, error) {
	out := make([]string, len(i.driver.queueNames))
	copy(out, i.driver.queueNames)
	return out, nil
}

// GetQueueInfo returns the wait / active / delayed / completed /
// failed counters for the named queue. InspectorInfo.Pending maps to
// mkq's wait bucket.
//
// Delayed = delayed bucket の件数 + repeat ZSET の件数。mkq の delayed bucket
// には予定 (cron / 初回の delayed enqueue) と retry-backoff 待ちが混ざっているが、
// ここでは数え分けない (#3962)。以前は `atm` で数え分けるために delayed を全件
// 本文まで読んでいた (#1187) が、使う側はどれも合計しか出さず、stream の
// queueStats が購読者の有無にかかわらず 10 秒ごとにこれを呼ぶので、落ちた
// サーバーへの再試行がたまるほど CPU と Redis を食っていた。本家の
// QueueStatsService も getJobCounts() だけを読む。一覧の側 (ListScheduledTasks /
// ListRetryTasks) は今も atm で分ける。
//
// Redis へは2往復 (#4220)。Counts の Lua と、残りの読み出しをまとめた
// pipeline。Counts に paused を数えさせると、meta.paused の HEXISTS が1往復
// 増え、下でも同じものを読むので、数えるバケットを指定する。
func (i *Inspector) GetQueueInfo(qname string) (*driver.InspectorInfo, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return nil, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	ctx := inspectorCtx()
	counts, err := q.Counts(ctx, mkq.JobBucketWait, mkq.JobBucketActive, mkq.JobBucketDelayed,
		mkq.JobBucketPrioritized, mkq.JobBucketCompleted, mkq.JobBucketFailed)
	if err != nil {
		return nil, fmt.Errorf("mkqdriver: counts %q: %w", qname, err)
	}
	pipe := i.driver.rdb.Pipeline()
	// Repeat ZSET の登録数を Delayed に加算する (mk-go #455)。
	// admin UI の Delayed カラムに、登録した定期ジョブを「予定数」として
	// 見せるため。mkq の addJobScheduler は次回発火の実体のジョブも
	// delayed に積むので、定期ジョブ 1 件は delayed と repeat の両方で
	// 数えられ、Delayed は 2 になる (以前からの挙動。#3962 のレビューで実測)。
	repeatCmd := pipe.ZCard(ctx, i.driver.repeatKey(qname))
	pausedCmd := pipe.HExists(ctx, i.driver.metaKey(qname), "paused")
	// 終わったジョブの累計は、job metrics の count から読む (#4220)。metrics を
	// 書かない構成 (MaxMetricsDataPoints が負) では、キーが無いのと区別が
	// つかないので読まない。
	var completedCmd, failedCmd *redis.StringCmd
	if i.driver.jobMetricsEnabled() {
		completedCmd = pipe.HGet(ctx, i.driver.metricsKey(qname, "completed"), "count")
		failedCmd = pipe.HGet(ctx, i.driver.metricsKey(qname, "failed"), "count")
	}
	// ここで読むものは、どれも失敗しても致命ではない。0 (と paused=false、
	// 累計は不明) として扱い、queue 全体を error 返却にしない (Counts が成功
	// した時点で UI 表示は救う方を優先)。HGET はキーが無いと redis.Nil を
	// 返し、Exec もそれを返すので、Exec の error は見ない。
	_, _ = pipe.Exec(ctx)
	repeatCount, _ := repeatCmd.Result()
	paused, _ := pausedCmd.Result()
	processed, hasProcessed := finishedTotal(completedCmd, failedCmd)

	// Size は「キューに居るジョブ数」= Pending + Active + Delayed + Failed。
	// **Completed は入れない** (完了済みは retention として保存されて
	// いるだけでキューの住人ではない)。
	return &driver.InspectorInfo{
		Queue:     qname,
		Size:      int(counts.Wait+counts.Active+counts.Delayed+counts.Prioritized+counts.Failed) + int(repeatCount),
		Active:    int(counts.Active),
		Pending:   int(counts.Wait),
		Completed: int(counts.Completed),
		Failed:    int(counts.Failed),
		Delayed:   int(counts.Delayed) + int(repeatCount),
		IsPaused:  paused,
		// 完了と、最後まで失敗したものの合計。本家の activeSincePrevTick は
		// worker がジョブを取り出した数 (失敗するものも含む) なので、失敗も
		// 数える。ただし数えるのは終わったジョブだけで、本家とは違い、再試行に
		// 回った試行と、stalled のまま上限を超えて failed になったジョブ
		// (どちらも metrics を書かない) は入らない。
		ProcessedTotal:    processed,
		HasProcessedTotal: hasProcessed,
		// BullMQ の Queue.qualifiedName。prefix は driver の設定なので、
		// 上位が "bull" を決め打ちしないようここで組む (#2689)。
		QualifiedName: i.driver.keyPrefix + ":" + qname,
	}, nil
}

// finishedTotal sums the `count` fields read by GetQueueInfo. A missing key
// counts as 0 (no job has finished that way yet). It reports false when the
// counts were not read or a read failed.
func finishedTotal(cmds ...*redis.StringCmd) (int64, bool) {
	var total int64
	for _, cmd := range cmds {
		if cmd == nil {
			return 0, false
		}
		n, err := cmd.Int64()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return 0, false
		}
		total += n
	}
	return total, true
}

// DispatchableCount returns the `wait` list length for the named queue,
// or 0 while the queue is paused.
//
// GetQueueInfo derives Pending from the same list (`Pending:
// int(counts.Wait)`), so outside a pause the two are exactly equal — this
// just skips the rest of the summary. **オートスケーラの 1Hz ポーリング用**で、
// admin 表示には使わない (#2605)。
//
// pause の判定は LLEN と同じ pipeline に載せる。コマンドはキューあたり 1 → 2 に
// 増えるが往復は 1 回のまま (#3166)。
func (i *Inspector) DispatchableCount(qname string) (int, error) {
	if i.driver.queueFor(qname) == nil {
		return 0, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	ctx := inspectorCtx()
	pipe := i.driver.rdb.Pipeline()
	waitLen := pipe.LLen(ctx, i.driver.waitKey(qname))
	paused := pipe.HExists(ctx, i.driver.metaKey(qname), "paused")
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("mkqdriver: dispatchable count %q: %w", qname, err)
	}
	if paused.Val() {
		return 0, nil
	}
	return int(waitLen.Val()), nil
}

// PauseQueue pauses the named queue via mkq's BullMQ-compatible Queue.Pause.
//
// mkq v1.1.0 (BullMQ 6) からは meta.paused フラグだけで dequeue を止め、ジョブは
// wait に残したまま動かさない (v5 は wait を paused list へ移していた)。だから
// pause 中も Pending に backlog が見える (DispatchableCount は pause 中 0 を返す)。
func (i *Inspector) PauseQueue(qname string) error {
	q := i.driver.queueFor(qname)
	if q == nil {
		return fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	if err := q.Pause(inspectorCtx()); err != nil {
		return fmt.Errorf("mkqdriver: pause %q: %w", qname, err)
	}
	return nil
}

// UnpauseQueue resumes the named queue via mkq's Queue.Resume (フラグを外し
// marker を poke して blocking worker を起こす)。v5 時代に paused list へ退避
// されたジョブが残っていれば、Resume がそれも wait へ戻す。
func (i *Inspector) UnpauseQueue(qname string) error {
	q := i.driver.queueFor(qname)
	if q == nil {
		return fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	if err := q.Resume(inspectorCtx()); err != nil {
		return fmt.Errorf("mkqdriver: resume %q: %w", qname, err)
	}
	return nil
}

// QueueMetrics returns BullMQ-compatible per-minute completed /
// failed history for the named queue. mkq's Worker writes these on
// finalise when WithJobMetrics is set (see Server.Start) — without
// it the lists do not exist and mkq.GetMetrics returns a zero-valued
// QueueMetrics, which we map to an empty driver.MetricsResult so
// admin handlers can detect the disabled state.
func (i *Inspector) QueueMetrics(qname, kind string) (*driver.MetricsResult, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return nil, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	var bucket mkq.JobBucket
	switch kind {
	case driver.MetricsKindCompleted:
		bucket = mkq.JobBucketCompleted
	case driver.MetricsKindFailed:
		bucket = mkq.JobBucketFailed
	default:
		return nil, fmt.Errorf("mkqdriver: invalid metrics kind %q", kind)
	}
	// LRANGE 0 -1 で全 bucket。Misskey TS フロントは無条件に全件
	// LRANGE してチャート全体を再描画するので、page 化は不要。
	m, err := q.GetMetrics(inspectorCtx(), bucket, 0, -1)
	if err != nil {
		return nil, fmt.Errorf("mkqdriver: get metrics %q/%s: %w", qname, kind, err)
	}
	return &driver.MetricsResult{
		Count: m.Meta.Count,
		Data:  m.Data,
	}, nil
}

// DeleteTask removes a job from the named queue regardless of its
// current bucket. Wraps mkq.RemoveJob; missing jobs return an
// ErrJobNotFound which we translate into a generic error to avoid
// leaking mkq internals to admin handlers.
func (i *Inspector) DeleteTask(qname, taskID string) error {
	q := i.driver.queueFor(qname)
	if q == nil {
		return fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	return q.RemoveJob(inspectorCtx(), taskID)
}

// DeleteAllPendingTasks drains the wait bucket. Returns the number of
// jobs that were removed; mkq's DrainPending does not currently report
// the count, so this returns 0 even on success. 呼び出し側 (admin の
// 「Remove all jobs」) は成功 / 失敗しか見ないので実害は無い。
func (i *Inspector) DeleteAllPendingTasks(qname string) (int, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return 0, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	if err := q.DrainPending(inspectorCtx()); err != nil {
		return 0, err
	}
	return 0, nil
}

// RunTask re-enqueues a task back into wait state. 呼び出し側は bucket を
// 知らずに「今すぐ実行」を要求してくるが、mkq では bucket 別に API が
// 分かれている:
//
//   - PromoteJob: delayed → wait 専用 (失敗時 `ErrJobNotInDelayed`)
//   - RetryJob:   failed → wait 専用
//
// よって PromoteJob を先に試し、delayed 状態でなければ RetryJob に
// fallback する。これで「Retry all queues now」(admin/queue/promote-jobs)
// が **delayed bucket (= scheduled + retry-backoff 待ち) と failed bucket
// (= permanent failure)** どちらの job も含めて promote できる (#1181)。
//
// 注意: #1187 以前は「retry-backoff は failed bucket に居る」と説明して
// いたが事実誤認。mkq の delayed bucket が両者を混在させている (#1187 で
// 訂正)。fallback ロジック自体は不変で、両 API を試すので両 bucket を
// 覆える。
//
// 両 path で job が見つからなかった場合は最初の (PromoteJob の) error を
// そのまま返す。job が wait や active など別 bucket に既に居る場合も
// 同様に PromoteJob の error が caller に届く。
//
// 注記: mkq の `RetryJob` は default で attempt 数 (`atm` / `ats` BullMQ
// HASH counter) を 0 リセットする (`WithResetAttempts(true)` 相当)。
// failed bucket から戻した job は「fresh start」になり、残り試行回数を
// 引き継がない。admin の「Retry all queues now」の運用としては、operator が
// 手動で promote した時点で fresh start が直感的なので意図通り。
func (i *Inspector) RunTask(qname, taskID string) error {
	q := i.driver.queueFor(qname)
	if q == nil {
		return fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	err := q.PromoteJob(inspectorCtx(), taskID)
	if errors.Is(err, mkq.ErrJobNotInDelayed) {
		return q.RetryJob(inspectorCtx(), taskID)
	}
	return err
}

// Close is a no-op — the underlying client is owned by the parent
// Driver.
func (i *Inspector) Close() error { return nil }

// ListPendingTasks returns up to pageSize entries from the wait
// bucket starting at the given (1-indexed) page.
func (i *Inspector) ListPendingTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.list(qname, mkq.JobBucketWait, page, pageSize)
}

// ListActiveTasks returns up to pageSize active tasks.
func (i *Inspector) ListActiveTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.list(qname, mkq.JobBucketActive, page, pageSize)
}

// ListCompletedTasks returns up to pageSize jobs retained in the completed
// bucket (mkq keeps finished jobs per WithKeepCompleted retention).
func (i *Inspector) ListCompletedTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.list(qname, mkq.JobBucketCompleted, page, pageSize)
}

// ListFailedTasks returns up to pageSize jobs retained in the failed bucket.
func (i *Inspector) ListFailedTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.list(qname, mkq.JobBucketFailed, page, pageSize)
}

// ListDelayedTasks returns up to pageSize entries of the whole delayed
// bucket (scheduled + retry-backoff), latest fire time first.
func (i *Inspector) ListDelayedTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.list(qname, mkq.JobBucketDelayed, page, pageSize)
}

// ListScheduledTasks returns up to pageSize tasks scheduled for first-time
// processing (= delayed bucket entries with `atm == 0`). cron / 初回
// delayed enqueue 等が含まれる。retry-backoff 待ち (= `atm > 0`) は
// `ListRetryTasks` 側に出る (#1187)。
func (i *Inspector) ListScheduledTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.listDelayedFiltered(qname, false /* want atm == 0 */, page, pageSize)
}

// ListRetryTasks returns up to pageSize tasks waiting for a retry attempt
// (= delayed bucket entries with `atm > 0`). mkq の delayed bucket は
// scheduled (cron 等) と retry-backoff 待ちが混在しており、後者だけを
// 抽出して admin UI の Retry tab に出す (#1187、mkq#64 close 時の手法)。
// permanent failure (= dead letter) は failed bucket に居て本 list には
// 含まれない。
func (i *Inspector) ListRetryTasks(qname string, page, pageSize int) ([]*driver.TaskSummary, error) {
	return i.listDelayedFiltered(qname, true /* want atm > 0 */, page, pageSize)
}

// listDelayedFiltered fetches the delayed bucket in full, filters by
// `atm` (= attemptsMade) according to retry, and applies page/pageSize
// in Go. Pagination is post-filter so callers see consistent counts.
//
// **全ページをたどる用途に使わない。** 呼ぶたびに delayed の全件を読むので、
// ページを進めると O(N²/pageSize) になる (#3169)。全件をたどるときは
// ListDelayedTasks を使い、振り分けは呼び出し側で行う。
func (i *Inspector) listDelayedFiltered(qname string, retry bool, page, pageSize int) ([]*driver.TaskSummary, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return nil, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 30
	}
	// 新しい順 (発火予定が遅い順) で取る。list と揃える (#3167)。
	listed, err := q.ListJobs(inspectorCtx(), mkq.JobBucketDelayed, 0, -1, false)
	if err != nil {
		return nil, fmt.Errorf("mkqdriver: list delayed %s: %w", qname, err)
	}
	// filter で集めた後 page/pageSize で slice する。post-filter pagination
	// なので「Retry に 5 件出ているはずだが page 1 が空」のような不整合が
	// 起きない。
	filtered := make([]*driver.TaskSummary, 0, len(listed))
	for _, lj := range listed {
		hasAttempts := lj.Job != nil && lj.Job.AttemptsMade > 0
		if hasAttempts != retry {
			continue
		}
		summary := jobToSummary(qname, string(mkq.JobBucketDelayed), lj.Job, lj.State)
		if summary == nil {
			continue
		}
		filtered = append(filtered, summary)
	}
	start := (page - 1) * pageSize
	if start >= len(filtered) {
		return []*driver.TaskSummary{}, nil
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	return filtered[start:end], nil
}

// GetTaskInfo returns the full snapshot for a single task. The
// state string is derived from the JobState timestamps because mkq's
// q.Get does not return the bucket directly — see deriveJobState.
func (i *Inspector) GetTaskInfo(qname, taskID string) (*driver.TaskSummary, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return nil, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	job, state, err := q.Get(inspectorCtx(), taskID)
	if err != nil {
		if errors.Is(err, mkq.ErrJobNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("mkqdriver: get job %q: %w", taskID, err)
	}
	return jobToSummary(qname, deriveJobState(state), job, state), nil
}

// deriveJobState maps a *mkq.JobState into a BullMQ bucket-name
// string by inspecting timestamp / error fields. mkq's q.Get does
// not include the bucket key (delayed / wait / prioritized are not
// distinguishable from JobState alone), so the heuristic only
// distinguishes terminal states (failed / completed) from in-flight
// (active) and the catch-all (wait). Admin UI rendering benefits
// most from the failed/completed labels — the wait/delayed
// distinction is rarely actionable from a single-job lookup.
func deriveJobState(st *mkq.JobState) string {
	if st == nil {
		return string(mkq.JobBucketWait)
	}
	switch {
	case !st.FinishedOn.IsZero() && st.FailedReason != "":
		return string(mkq.JobBucketFailed)
	case !st.FinishedOn.IsZero():
		return string(mkq.JobBucketCompleted)
	case !st.ProcessedOn.IsZero():
		return string(mkq.JobBucketActive)
	default:
		return string(mkq.JobBucketWait)
	}
}

// list normalises mkq.ListJobs inputs (1-indexed page/pageSize) into
// 0-indexed [start, end] zranges and decodes the resulting jobs into
// driver.TaskSummary slices, newest first (BullMQ getJobs with asc=false).
func (i *Inspector) list(qname string, bucket mkq.JobBucket, page, pageSize int) ([]*driver.TaskSummary, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return nil, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 30
	}
	start := int64((page - 1) * pageSize)
	end := start + int64(pageSize) - 1

	// **新しい順で取る (#3167)。** upstream の admin/queue/jobs は
	// `queue.getJobs(types, 0, 100)` で asc=false (新しい順)。古い順だと、
	// 完了済みが数万件溜まったキューで何か月も前の job しか見えない。
	// 予約投稿の取り消し (`ClearScheduledNote`) と admin の clear / promote は
	// 全ページをたどってから消す・促進するので、並びに依存しない (#3169)。
	// **ページの添字の範囲だけを読む。** たどり切っても読み出しは件数分で済む
	// (振り分けた一覧の listDelayedFiltered は、呼ぶたびに delayed の全件を読む)。
	jobs, err := q.ListJobs(inspectorCtx(), bucket, start, end, false)
	if err != nil {
		return nil, fmt.Errorf("mkqdriver: list %s/%s: %w", qname, bucket, err)
	}
	out := make([]*driver.TaskSummary, 0, len(jobs))
	for _, lj := range jobs {
		// jobToSummary returns nil when lj.Job is nil. mkq's current
		// ListJobs contract returns non-nil entries, but the contract
		// is not strict — guard here so callers iterating *TaskSummary
		// never see a nil entry that would NPE downstream.
		summary := jobToSummary(qname, string(bucket), lj.Job, lj.State)
		if summary == nil {
			continue
		}
		out = append(out, summary)
	}
	return out, nil
}

// jobToSummary converts a mkq Job + JobState pair into the driver-
// neutral TaskSummary shape. The Type field is taken from the
// framedPayload wrapper rather than mkq's BullMQ Job.name since the
// latter does not survive scheduled-fire dispatch.
func jobToSummary(queue, state string, job *mkq.Job[framedPayload], st *mkq.JobState) *driver.TaskSummary {
	if job == nil {
		return nil
	}
	body := job.Data.payload()
	if job.Data.readErr != nil {
		body = unreadableJobData(len(job.Data.Body))
	}
	taskType := job.Data.Type
	if taskType == "" {
		// Fallback for foreign jobs lacking the framing — surface the
		// BullMQ Job.name so admin UIs at least show *something*.
		taskType = job.Name
	}
	s := &driver.TaskSummary{
		ID:         job.ID,
		Queue:      queue,
		Type:       taskType,
		State:      state,
		Payload:    body,
		Retried:    job.AttemptsMade,
		EnqueuedAt: job.Timestamp,
		// ProcessedBy = mkq `pb` (BullMQ job.processedBy)。job マップから
		// buildJob が常に詰めるので追加 Redis 呼び出しは無い。未処理 job は空。
		ProcessedBy: job.ProcessedBy,
	}
	if st != nil {
		// **BullMQ の HASH をそのまま運ぶ (#2689)。** admin の job 詳細は
		// 保存されている値を出すのが正しく、driver 側で組み立て直すと
		// 知らない key が黙って消える。
		s.Opts = st.Opts
		s.Delay = st.Delay
		s.Stacktrace = st.Stacktrace
		s.ReturnValue = st.ReturnValue
		s.Progress = st.Progress
		s.AttemptsAt = st.AttemptsAt
		// CompletedAt は「成功完了したジョブ」のみセット。
		// failed (FailedReason != "") の場合は LastFailedAt
		// 側に出すので、ここでは触らない。admin UI が completedAt 列を
		// 失敗ジョブにも表示してしまうと operator が混乱するため。
		if !st.FinishedOn.IsZero() && st.FailedReason == "" {
			s.CompletedAt = st.FinishedOn
		}
		if st.FailedReason != "" {
			s.LastErr = st.FailedReason
			s.LastFailedAt = st.FinishedOn
		}
		// ProcessedAt = Bull job.processedOn (過去: 直近のディスパッチ時刻)。
		// admin job 詳細の "Processed at" 表示に使う (#1398)。
		s.ProcessedAt = st.ProcessedOn
		// NextProcessAt は本来「次に処理される時刻」(将来) を意味するミラー。
		// mkq の JobState は未来の retry 予定時刻を持たないので zero のまま残す。
		// delayed bucket の予定時刻が必要になった場合は別途 ZSET score を読む。
	}
	return s
}

// inspectorCtx returns a Background context. The driver.Inspector
// interface does not thread context.Context, but mkq's inspector
// paths talk directly to Redis (no Lua loops, no waits) so the
// underlying Redis client's read/write timeouts already bound the
// call. Adding a per-call context.WithTimeout here would leak
// timers because driver.Inspector methods cannot return a cleanup
// closure to the caller.
func inspectorCtx() context.Context {
	return context.Background()
}

// GetTaskLogs returns the job's log lines (BullMQ `<job>:logs`).
//
// mk-go 自身は現状 log を書かないが、**drop-in で TS が書いた job**や、
// 将来 processor が Job.Log を使った場合にそのまま読める。空の job と
// 存在しない job は BullMQ 同様に区別しない。
func (i *Inspector) GetTaskLogs(qname, taskID string, start, end int64) ([]string, int64, error) {
	q := i.driver.queueFor(qname)
	if q == nil {
		return nil, 0, fmt.Errorf("mkqdriver: unknown queue %q", qname)
	}
	got, err := q.GetJobLogs(inspectorCtx(), taskID, start, end)
	if err != nil {
		return nil, 0, fmt.Errorf("mkqdriver: get job logs %q: %w", taskID, err)
	}
	return got.Logs, got.Count, nil
}

// unreadableJobData is what the inspector shows instead of job data
// framedPayload.UnmarshalJobData could not read.
//
// **中身は出さない** (#4274)。管理画面の伏せる処理は
// payload の一番上の欄しか見ないので、読めない data (framing を含む) をそのまま
// 出すと、中の task の payload の秘密の欄 (webhook の overrideSecret など) が
// 伏せられずに出る。大きさだけを出す。
func unreadableJobData(n int) []byte {
	return []byte(fmt.Sprintf("unreadable job data (%d bytes)", n))
}
