// Package queue is the driver-neutral facade for mk-go's job queue.
// Callers depend on this package (Enqueuer, Server, Inspector,
// Scheduler) without taking a compile-time dependency on the
// underlying queue runtime — that lives behind queue/driver.
//
// AP delivery, webhooks, web push, and maintenance / chart cron
// jobs all flow through this package. Swapping the driver touches only
// the wiring code that constructs the driver.Driver in internal/server.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/elythia-network/elythia/internal/queue/driver"
)

// mustMarshal serializes a payload via json.Marshal. mk-go の queue
// payload は string / []byte / 単純な struct のみで構成されている
// ため Marshal は失敗しない。エラー戻り値を呼び出し側に伝播させる
// より panic で wiring バグを早期発見できる方を選んでいる。
func mustMarshal(v any) []byte {
	body, err := json.Marshal(v)
	if err != nil {
		panic("queue: marshal payload: " + err.Error())
	}
	return body
}

// QueueName is the queue used for AP delivery jobs.
const QueueName = "deliver"

// ExportQueueName is the queue for export/import jobs.
const ExportQueueName = "export"

// PushQueueName is the queue for Web Push delivery jobs.
const PushQueueName = "push"

// WebhookQueueName is the queue for user + system webhook delivery jobs.
const WebhookQueueName = "webhook"

// ObjectStorageQueueName is the queue for object storage housekeeping
// (object の実体削除 / リモートキャッシュ一括削除)。upstream Misskey も同名の
// queue を持つ (#2325)。
const ObjectStorageQueueName = "objectStorage"

// InboxQueueName is the queue for inbound ActivityPub activity processing
// (#534). Misskey TS uses the same name (lower-case "inbox") for BullMQ
// drop-in compat.
const InboxQueueName = "inbox"

// RelationshipQueueName is the queue for per-pair relationship jobs
// (follow / unfollow / block / unblock). Misskey TS uses the same name.
//
// #2403 まではこれらが deliver queue に相乗りしていた。大量 follow
// (アカウント移行 / import / follow 爆撃) が発生すると relationship job が
// deliver の worker を占有して AP 配信そのものを詰まらせるため、独立して
// back-pressure できるよう分離した。
const RelationshipQueueName = "relationship"

// AllQueueNames returns every queue mk-go operates, in the order the admin
// UI lists them.
//
// **queue 名を手で並べ直す場所を増やさない (#2690)。** admin の
// pause / resume は upstream の QUEUE_TYPES を手書きで持っていたため、
// mk-go が queue を足しても追従せず、push / export / webhook / maintenance の
// タブで一時停止が 400 になっていた。名前の一覧が要る側はここを引くこと。
//
// maintenance は scheduler 側の定数なので明示的に含める (同じパッケージ)。
func AllQueueNames() []string {
	return []string{
		QueueName,
		InboxQueueName,
		PushQueueName,
		ExportQueueName,
		WebhookQueueName,
		MaintenanceQueueName,
		ObjectStorageQueueName,
		RelationshipQueueName,
	}
}

// Enqueuer abstracts task enqueueing for callers (DeliverService,
// admin handlers, etc.). The interface is driver-neutral so callers
// can be unit-tested with mocks.
type Enqueuer interface {
	EnqueueDeliver(payload DeliverPayload, opts ...driver.EnqueueOption) error
	EnqueueExport(payload ExportPayload) error
	EnqueueImport(payload ImportPayload) error
	EnqueueWebPush(ctx context.Context, payload WebPushPayload) error
	EnqueueUserWebhook(ctx context.Context, payload WebhookPayload) error
	EnqueueSystemWebhook(ctx context.Context, payload WebhookPayload) error
	EnqueueInbox(ctx context.Context, payload InboxPayload) error
	EnqueuePostScheduledNote(payload PostScheduledNotePayload, opts ...driver.EnqueueOption) error
	// ClearScheduledNote は noteDraftId に該当する全 delayed task を queue
	// から削除する。upstream Misskey TS の `NoteDraftService.clearSchedule`
	// と同 pattern で線形探索 (= page-by-page で全 delayed task を走査し、
	// payload.NoteDraftID 一致を DeleteTask)。caller (NoteDraftService.update
	// / delete) が re-schedule / unschedule する際に呼ぶ (#1045 Phase 2-C)。
	// before 以降に積まれた task は消さない。
	ClearScheduledNote(ctx context.Context, draftID string, before time.Time) error
	Close() error
}

// Client wraps a driver.Client and implements Enqueuer.
//
// 通常 SetPolicy は server 構築時 1 度だけ呼ばれるため概念上 race は無い
// が、SetPolicy が exported method として公開されていることから将来の
// foot-gun を避けるため policies map は sync.RWMutex で保護する (#531
// review)。read 経路 (EnqueueDeliver) は RLock のみで、token contention
// は実質ゼロ。
type Client struct {
	inner driver.Client
	// inspector は ClearScheduledNote 等の delayed task 走査経路で使う
	// (#1045 Phase 2-C)。enqueue 経路は inner.Client のみ使用、inspector
	// は lazy に Driver から取得しキャッシュする。
	inspector driver.Inspector
	// clearSlot は ClearScheduledNote の走査を 1 本ずつにする (容量 1)。待つのを
	// 途中でやめられるように、mutex ではなく channel にしてある。
	clearSlot chan struct{}

	mu       sync.RWMutex
	policies PolicyMap
}

// NewClient constructs a Client backed by the supplied driver.
func NewClient(d driver.Driver) *Client {
	return &Client{
		inner:     d.Client(),
		inspector: d.Inspector(),
		clearSlot: make(chan struct{}, 1),
	}
}

// SetPolicy registers a runtime Policy for queueName. EnqueueDeliver
// consults this when the caller doesn't specify WithMaxRetry. Subsequent
// calls overwrite any prior policy for the same queue.
func (c *Client) SetPolicy(queueName string, p Policy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.policies == nil {
		c.policies = make(PolicyMap)
	}
	c.policies[queueName] = p
}

// policyFor returns the Policy for queueName under RLock. Falls back to the
// zero Policy when no entry is registered (PolicyMap.PolicyFor も nil-safe
// だが、ここで lock を取り抜いてから map lookup する必要がある)。
func (c *Client) policyFor(queueName string) Policy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.policies.PolicyFor(queueName)
}

// retentionOpts returns the driver-neutral options derived from the
// queue's Policy (KeepCompleted / KeepCompletedAge / KeepFailed /
// KeepFailedAge). All Enqueue* helpers pre-pend this output so the
// BullMQ-compatible removeOnComplete / removeOnFail are wired uniformly
// across deliver / inbox / export / push / webhook (#1193)。
//
// 自前で Policy を引いていない caller 向けの薄い wrapper。MaxAttempts も
// 見たい caller は policyFor を呼んでから retentionOptsFromPolicy を直接
// 使うことで RLock を 1 回に抑えられる (EnqueueDeliver / EnqueueInbox 経路)。
func (c *Client) retentionOpts(queueName string) []driver.EnqueueOption {
	return retentionOptsFromPolicy(c.policyFor(queueName))
}

// retentionOptsFromPolicy is the lock-free core of retentionOpts. 各 field は
// 0 (= unset) のとき option を emit しない (driver default = unlimited retention)
// ように `> 0` で guard。これは driver-neutral layer の `WithKeepFailed` /
// `WithKeepCompleted` の 0-skip semantic と同じ規約 (mkqdriver/option.go の
// 対応 guard 参照)。
func retentionOptsFromPolicy(p Policy) []driver.EnqueueOption {
	out := make([]driver.EnqueueOption, 0, 4)
	if p.KeepCompleted > 0 {
		out = append(out, driver.WithKeepCompleted(p.KeepCompleted))
	}
	if p.KeepCompletedAge > 0 {
		out = append(out, driver.WithKeepCompletedAge(p.KeepCompletedAge))
	}
	if p.KeepFailed > 0 {
		out = append(out, driver.WithKeepFailed(p.KeepFailed))
	}
	if p.KeepFailedAge > 0 {
		out = append(out, driver.WithKeepFailedAge(p.KeepFailedAge))
	}
	return out
}

// backoffOptFromPolicy returns the retry backoff option for a federation
// queue. Policy override が指定されていればそれを使い、未指定なら deliver /
// inbox の既定 (= Misskey TS httpRelatedBackoff の custom strategy) に
// フォールバックする (#1405 / #1406, mkq#67)。custom は delay 不要なので
// BackoffType=="custom" 単体で override 成立、built-in は delay>0 も要求する。
func backoffOptFromPolicy(p Policy) driver.EnqueueOption {
	switch {
	case p.BackoffType == driver.BackoffCustom:
		return driver.WithBackoff(driver.BackoffCustom, 0)
	case p.BackoffType != "" && p.BackoffDelay > 0:
		return driver.WithBackoff(p.BackoffType, p.BackoffDelay)
	case p.BackoffType != "":
		// built-in backoff (fixed/exponential) は delay が必須なのに未指定。
		// delay=0 のまま当てるとリトライが遅延0で即時連打になり危険なので、
		// 設定ミスを警告したうえで federation 既定 backoff にフォールバックする (#1409)。
		slog.Warn("queue: built-in backoff type specified without a positive delay; falling back to federation backoff",
			"backoffType", p.BackoffType, "backoffDelay", p.BackoffDelay)
		return driver.WithFederationBackoff()
	default:
		return driver.WithFederationBackoff()
	}
}

// EnqueueDeliver puts a deliver task on the queue. opts override the
// default queue selection if they include WithQueue, but normal
// callers should pass payload-only and let the queue routing stay
// fixed.
//
// 当該キューの Policy.MaxAttempts が 0 でなければ、WithMaxRetry を
// caller opts より先に積んで default として扱う。caller が
// WithMaxRetry を渡したときは ApplyEnqueueOptions の last-write-wins で
// caller 側が勝つ (#495)。
//
// MaxAttempts は BullMQ semantics の総試行回数 (TS Misskey YAML 互換)。
// driver.WithMaxRetry は「初回 + N 回 retry」の N なので N-1 を渡す。
// MaxAttempts=1 なら WithMaxRetry(0) = 「retry なし、初回のみ」になる
// (#531 review)。
func (c *Client) EnqueueDeliver(payload DeliverPayload, opts ...driver.EnqueueOption) error {
	// json.Marshal を通さずに直接呼ぶ。通すと MarshalJSON の出力をもう一度
	// 走査 (compact) するので、1 つの投稿で inbox の数だけ積む配送では無駄が
	// 大きい (#3614)。出力は json.Marshal と同じバイト列になる。
	body, err := payload.MarshalJSON()
	if err != nil {
		return fmt.Errorf("queue: marshal deliver payload: %w", err)
	}
	return c.inner.Enqueue(context.Background(), TaskTypeDeliver, body, c.deliverOpts(opts)...)
}

// deliverBulkSize is how many jobs EnqueueDelivers sends in one round trip.
//
// 1 往復の応答は 1 つの ReadTimeout の中で読む。応答を失うと、その往復の全部が
// 「積まれたか分からない」になるので、大きくしすぎない。
const deliverBulkSize = 200

// EnqueueDelivers enqueues payloads with the same options as EnqueueDeliver, in
// a few round trips instead of one per payload (#4585). On failure it returns
// the index of the first payload that failed and its error.
//
// 1 往復が失敗しても、残りは送る。接続の瞬断 1 回で、まだ送っていない宛先まで
// 諦めないため。続けて 2 往復失敗したら、Redis が落ちているとみて止める。
func (c *Client) EnqueueDelivers(payloads []DeliverPayload, opts ...driver.EnqueueOption) (int, error) {
	bulk, ok := c.inner.(driver.BulkClient)
	if !ok {
		for i, payload := range payloads {
			if err := c.EnqueueDeliver(payload, opts...); err != nil {
				return i, err
			}
		}
		return 0, nil
	}
	merged := c.deliverOpts(opts)
	failed, firstErr, inARow := 0, error(nil), 0
	for start := 0; start < len(payloads); start += deliverBulkSize {
		chunk := payloads[start:min(start+deliverBulkSize, len(payloads))]
		bodies := make([][]byte, len(chunk))
		for i, payload := range chunk {
			body, err := payload.MarshalJSON()
			if err != nil {
				return start + i, fmt.Errorf("queue: marshal deliver payload: %w", err)
			}
			bodies[i] = body
		}
		if i, err := bulk.EnqueueBulk(context.Background(), TaskTypeDeliver, bodies, merged...); err != nil {
			if firstErr == nil {
				failed, firstErr = start+i, err
			}
			if inARow++; inARow == 2 {
				break
			}
			continue
		}
		inARow = 0
	}
	return failed, firstErr
}

// deliverOpts returns the options of a deliver job, with opts after them.
func (c *Client) deliverOpts(opts []driver.EnqueueOption) []driver.EnqueueOption {
	// 1 回の policyFor で MaxAttempts と retention の両方を済ませる
	// (RLock 1 回 / map lookup 1 回に集約)。
	p := c.policyFor(QueueName)
	// MarshalJSON はどちらの形でも encoding/json と同じ書き方の object を返す
	// ので、driver の検査を省かせる (宛先の数だけ積むので、#3614)。
	base := []driver.EnqueueOption{driver.WithQueue(QueueName), driver.WithVerbatimJSONPayload()}
	if p.MaxAttempts > 0 {
		base = append(base, driver.WithMaxRetry(p.MaxAttempts-1))
	}
	// 失敗時は exponential backoff で再試行する。backoff が無いと mkq は
	// 遅延0で即再 enqueue し、落ちている配送先を連打 + delayed に滞在しない
	// ため admin の Delayed が常に空に見える。Policy で上書き可 (#1405 / #1406)。
	base = append(base, backoffOptFromPolicy(p))
	// completed / failed bucket retention を Policy から組み立てる (#1184 / #1193)。
	base = append(base, retentionOptsFromPolicy(p)...)
	return append(base, opts...)
}

// EnqueuePostScheduledNote enqueues a deferred publish task for a draft
// flagged with `isActuallyScheduled=true`. caller は WithProcessIn(delay)
// で `scheduledAt - now` を指定する想定 (#1040)。
func (c *Client) EnqueuePostScheduledNote(payload PostScheduledNotePayload, opts ...driver.EnqueueOption) error {
	body := mustMarshal(payload)
	p := c.policyFor(QueueName)
	base := []driver.EnqueueOption{driver.WithQueue(QueueName)}
	// **attempts を積む** (#3121)。積まないと mkq の `attempts <= 0` で
	// **初回失敗でそのまま failed** になり、publish 前の一時的な DB 障害だけで
	// 予約投稿が失われる。publish そのものの失敗は processor が ack するので
	// (二重 publish / 二重通知を避けるための意図的な設計、#2106 L61)、ここで
	// retry されるのは **publish に到達する前の失敗だけ**。
	//
	// **policy は deliver キューのもの** (`QueueName` == "deliver")。この job は
	// 元から deliver に積んでいるので専用の設定項目は無く、`deliverJobMaxAttempts`
	// を 1 にした運用では予約投稿も retry しない。既定 (12) では backoff が
	// `(2^n-1)*60s` なので、publish 前の失敗が続くと最大 30 時間ほど遅れて
	// 公開されうる。その間に予約時刻を変えても取り消せるよう、
	// `ClearScheduledNote` は retry bucket も走査する。
	if p.MaxAttempts > 0 {
		base = append(base, driver.WithMaxRetry(p.MaxAttempts-1))
	}
	base = append(base, backoffOptFromPolicy(p))
	base = append(base, retentionOptsFromPolicy(p)...)
	merged := append(base, opts...)
	return c.inner.Enqueue(context.Background(), TaskTypePostScheduledNote, body, merged...)
}

// clearScheduledNotePageSize は ClearScheduledNote の line scan で 1 度に
// fetch する task 件数。inspector の page 単位走査で memory pressure を
// 抑えつつ大量 delayed task の場合も全件走査できる pragmatic な閾値。
const clearScheduledNotePageSize = 100

// clearScheduledNoteWait bounds how long ClearScheduledNote waits for the walk
// of another call. API の要求の中で待つので、応答が返らなくなるほどは待たせない。
const clearScheduledNoteWait = 10 * time.Second

// ClearScheduledNote scans the deliver queue for tasks matching
// noteDraftId == draftID that were enqueued before before, and deletes them.
// inspector が未配線の
// 場合は no-op (= test fixture / wire 未配線 path)。upstream の線形探索
// と同 pattern (`getJobs(['delayed', 'waiting', 'active'])` → match →
// `job.remove()`) を driver の inspector API で再現する。
//
// **delayed は scheduled と retry を合わせて走査する** (#3121)。attempts を
// 積むようになったので、予約投稿の job は「backoff 待ち」の状態を取りうる。
// そちらは `ListRetryTasks` にしか出ないので、scheduled だけ見ていると
// **取り消しや再スケジュールが古い job に届かず、backoff 明けに予定と違う
// 時刻で公開される** (取り消しは draft が消えているので processor 側が
// not-found で ack して救われるが、再スケジュールは draft が残るので救われない)。
// 両方を出す `ListDelayedTasks` でたどる。振り分けた一覧は、1 ページ読むたびに
// delayed の全件を読み直すので、ページを進めると O(N²) になる (#3169)。
//
// 削除 failure は集約して error として返す。**caller は log を残すが 500 には
// しない** — draft の更新 / 削除そのものは成功しており、そこを 500 にすると
// 「保存できたのに失敗と表示される」ほうが利用者に不利益。upstream も
// `clearSchedule` を fire-and-forget で呼ぶ。
//
// **before 以降に積まれた job は残す。** before は、呼び出し側が下書きの行を書き
// 換える直前の時刻。走査には時間がかかるので、その間に別の要求が同じ下書きを予約し
// 直すことがある。区別せずに消すと、後の要求の job まで消え、行は予約済みなのに
// 公開されない。この要求より前に行を書いた要求の job が before より後に積まれて残る
// ことはあるが、job は発火したときに下書きの行を見て、予約が無ければ何もせず、時刻が
// まだなら待つ (PostScheduledNoteProcessor) ので、早く公開することも、取り消した
// 予約を公開することも無い。時刻を比べるので、API を複数のホストで動かすなら時計を
// 合わせておくこと。
//
// 他の呼び出しの走査を待つのは clearScheduledNoteWait まで。ctx が切れても諦める。
// 諦めたときに残る job も、同じ理由で害は無い。
//
// **active な job は消せない。** mkq の `RemoveJob` は locked な job に
// `ErrJobActive` を返す。走査に active を含めているのは「実行中のものを
// 見つけて報告する」ためで、消せるわけではない (実行が終われば
// completed / failed へ移るので、そこで初めて消える)。
func (c *Client) ClearScheduledNote(ctx context.Context, draftID string, before time.Time) error {
	if c.inspector == nil {
		return nil
	}
	// 滞留を本文ごと読むので、同時に走らせると読んだ分だけメモリと Redis の負荷が
	// 重なる。頻度の低い操作なので、待たせて 1 本ずつにする。
	waitCtx, cancel := context.WithTimeout(ctx, clearScheduledNoteWait)
	defer cancel()
	select {
	case c.clearSlot <- struct{}{}:
	case <-waitCtx.Done():
		return fmt.Errorf("queue: waiting for another scheduled note scan: %w", waitCtx.Err())
	}
	defer func() { <-c.clearSlot }()
	var firstErr error
	// **wait / active も走査する。** upstream の `NoteDraftService` は
	// `getJobs(['delayed', 'waiting', 'active'])` の 3 バケットを見る。
	// delayed と retry だけだと、予約時刻が来て job が wait へ昇格した後
	// (ワーカーが詰まっている / キューが pause 中 / backlog が大きいと長い窓に
	// なる) に利用者が時刻を**後ろへ**変更したとき、古い job が消されずに
	// そのまま発火し、**取り消したはずの時刻で公開される**。
	for _, bucket := range []struct {
		name string
		list func(string, int, int) ([]*driver.TaskSummary, error)
	}{
		{"delayed", c.inspector.ListDelayedTasks},
		{"pending", c.inspector.ListPendingTasks},
		{"active", c.inspector.ListActiveTasks},
	} {
		if err := c.clearScheduledNoteIn(bucket.name, bucket.list, draftID, before, &firstErr); err != nil {
			return err
		}
	}
	return firstErr
}

// clearScheduledNoteIn は ClearScheduledNote の 1 bucket 分の走査。列挙自体の
// 失敗は即 return (見落としたまま「消した」と言わない)、削除の失敗は集約する。
//
// **たどり終えてから消す。** 一覧は添字の範囲で切るので、たどりながら消すと
// 後ろの task が前へ詰まり、次のページで読み飛ばす (#3169)。走査中に新しい
// job が入って既に読んだ task が次のページにもう一度出ることがあるので、ID で
// 重複を除く。
func (c *Client) clearScheduledNoteIn(bucket string, list func(string, int, int) ([]*driver.TaskSummary, error), draftID string, before time.Time, firstErr *error) error {
	var ids []string
	seen := make(map[string]struct{})
	// 一覧の取得に途中で失敗しても、それまでに見つけた job は消してから返す。
	// 残すと、時刻を変えた予約投稿が古い時刻で公開される。
	defer func() {
		for _, id := range ids {
			if derr := c.inspector.DeleteTask(QueueName, id); derr != nil {
				if *firstErr == nil {
					*firstErr = fmt.Errorf("delete task %s: %w", id, derr)
				}
			}
		}
	}()
	for page := 1; ; page++ {
		tasks, err := list(QueueName, page, clearScheduledNotePageSize)
		if err != nil {
			return fmt.Errorf("list %s tasks: %w", bucket, err)
		}
		// 短いページでは止めず、空のページまで進む。mkq は HASH が既に無い
		// job を飛ばすので、途中のページが 100 件に満たないことがある。
		if len(tasks) == 0 {
			return nil
		}
		for _, t := range tasks {
			if t == nil || t.Type != TaskTypePostScheduledNote {
				continue
			}
			if _, dup := seen[t.ID]; dup {
				continue
			}
			// job の時刻はミリ秒までなので、before も揃えて比べる。同じミリ秒なら残す
			// (残すほうは害が無い)。
			if t.EnqueuedAt.UnixMilli() >= before.UnixMilli() {
				continue
			}
			payload, derr := DecodePostScheduledNotePayload(t.Payload)
			if derr != nil {
				// 破損 payload は skip (caller の問題ではなく、開発時に
				// payload 型を変えた際の遷移期 noise を握り潰す)。
				continue
			}
			if payload.NoteDraftID != draftID {
				continue
			}
			seen[t.ID] = struct{}{}
			ids = append(ids, t.ID)
		}
	}
}

// EnqueueExport puts an export task on the queue.
func (c *Client) EnqueueExport(payload ExportPayload) error {
	body := mustMarshal(payload)
	base := []driver.EnqueueOption{driver.WithQueue(ExportQueueName)}
	base = append(base, c.retentionOpts(ExportQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeExport, body, base...)
}

// EnqueueImport puts an import task on the queue.
func (c *Client) EnqueueImport(payload ImportPayload) error {
	body := mustMarshal(payload)
	base := []driver.EnqueueOption{driver.WithQueue(ExportQueueName)}
	base = append(base, c.retentionOpts(ExportQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeImport, body, base...)
}

// EnqueueImportCustomEmojis puts an admin emoji-zip import task on the
// export queue. Misskey 本家も同じ "dbQueue" (低優先) に積んでいる。
func (c *Client) EnqueueImportCustomEmojis(payload ImportCustomEmojisPayload) error {
	body := mustMarshal(payload)
	base := []driver.EnqueueOption{driver.WithQueue(ExportQueueName)}
	base = append(base, c.retentionOpts(ExportQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeImportCustomEmojis, body, base...)
}

// EnqueueInbox puts an inbound ActivityPub activity onto the inbox queue
// (#534). HTTP handler 側で signature 検証 + host block + chart hook を
// 同期で済ませた後、重い Process(body) だけを worker に逃がすために使う。
//
// Policy.MaxAttempts (= inboxJobMaxAttempts と同じ BullMQ 規約) が
// セットされていれば WithMaxRetry に N-1 で適用される。EnqueueInbox は
// 現状 caller opts を受け取らない (inbox 経路は単一の固定 enqueue で
// 十分なため)。将来オプション渡しが必要になったら EnqueueDeliver と同じ
// variadic pattern に揃える。
func (c *Client) EnqueueInbox(ctx context.Context, payload InboxPayload) error {
	// EnqueueDeliver と同じ理由で、json.Marshal を通さない (#3614)。
	body, err := payload.MarshalJSON()
	if err != nil {
		return fmt.Errorf("queue: marshal inbox payload: %w", err)
	}
	// EnqueueDeliver と同じ理由で 1-shot lookup (#1184 / #1193)。
	p := c.policyFor(InboxQueueName)
	base := []driver.EnqueueOption{driver.WithQueue(InboxQueueName), driver.WithVerbatimJSONPayload()}
	if p.MaxAttempts > 0 {
		base = append(base, driver.WithMaxRetry(p.MaxAttempts-1))
	}
	// deliver と同じく exponential backoff で再試行する。Policy で上書き可
	// (#1405 / #1406)。
	base = append(base, backoffOptFromPolicy(p))
	base = append(base, retentionOptsFromPolicy(p)...)
	return c.inner.Enqueue(ctx, TaskTypeInbox, body, base...)
}

// EnqueueWebPush puts a Web Push delivery task on the push queue.
func (c *Client) EnqueueWebPush(ctx context.Context, payload WebPushPayload) error {
	body := mustMarshal(payload)
	base := []driver.EnqueueOption{driver.WithQueue(PushQueueName)}
	base = append(base, c.retentionOpts(PushQueueName)...)
	return c.inner.Enqueue(ctx, TaskTypeWebPush, body, base...)
}

// EnqueueUserWebhook puts a user webhook delivery task on the webhook
// queue. Retry policy: 4 attempts, or a single attempt when
// payload.SingleAttempt is set (test sends). 4xx は processor 側で ErrSkipRetry
// として扱うため実際のリトライ対象は 5xx とネットワークエラーに限られる。
func (c *Client) EnqueueUserWebhook(ctx context.Context, payload WebhookPayload) error {
	body := mustMarshal(payload)
	// #2106 L59: upstream QueueService は BullMQ attempts:4 (= 総試行 4 回)。
	// mkqdriver は WithMaxRetry(N)→WithAttempts(N+1) 変換なので総試行 4 には
	// WithMaxRetry(3) が正しい (deliver/inbox と同じ total→MaxRetry 規約)。
	// テスト送信は本家と同じく 1 回だけ (#3278)。
	maxRetry := 3
	if payload.SingleAttempt {
		maxRetry = 0
	}
	base := []driver.EnqueueOption{
		driver.WithQueue(WebhookQueueName),
		driver.WithMaxRetry(maxRetry),
		// deliver/inbox と同じ custom backoff を webhook 配送にも付与する。
		// worker 側 strategy は全 queue に登録済みなので enqueue 側で付けるだけで
		// 段階的なリトライ間隔が効く (#1408)。
		driver.WithFederationBackoff(),
	}
	base = append(base, c.retentionOpts(WebhookQueueName)...)
	return c.inner.Enqueue(ctx, TaskTypeUserWebhook, body, base...)
}

// EnqueueSystemWebhook puts a system webhook delivery task on the webhook queue.
func (c *Client) EnqueueSystemWebhook(ctx context.Context, payload WebhookPayload) error {
	body := mustMarshal(payload)
	// #2106 L59: upstream 総試行 4 回に揃える (WithMaxRetry(3)+1=4)。
	// テスト送信は本家と同じく 1 回だけ (#3262)。
	maxRetry := 3
	if payload.SingleAttempt {
		maxRetry = 0
	}
	base := []driver.EnqueueOption{
		driver.WithQueue(WebhookQueueName),
		driver.WithMaxRetry(maxRetry),
		// user webhook と同様に custom backoff を付与する (#1408)。
		driver.WithFederationBackoff(),
	}
	base = append(base, c.retentionOpts(WebhookQueueName)...)
	return c.inner.Enqueue(ctx, TaskTypeSystemWebhook, body, base...)
}

// objectStorageDeleteMaxRetry is the number of retries (on top of the initial
// try) allowed for an object delete.
//
// upstream は `attempts` を設定しないので BullMQ default = 単発試行になり、
// 失敗した実体は failed job として残るだけで自動復旧しない。object storage の
// 一時的な 5xx / タイムアウトは指数バックオフで待てば大抵回復するので、
// mk-go は再試行する側に倒す (この差分は docs/divergence.md に記載)。
const objectStorageDeleteMaxRetry = 4

// EnqueueDeleteObjectStorageFile puts an object-storage delete task on the
// queue. key は drive_file の accessKey / thumbnailAccessKey /
// webpublicAccessKey のいずれか。
//
// Mirrors upstream `QueueService.createDeleteObjectStorageFileJob` (#2325).
// ローカル FS 保存 (storedInternal=true) の実体は upstream 同様に呼び出し側で
// 同期削除するので、ここへは積まない。
func (c *Client) EnqueueDeleteObjectStorageFile(key string) error {
	body := mustMarshal(ObjectStorageDeleteFilePayload{Key: key})
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(objectStorageDeleteMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeObjectStorageDeleteFile, body, base...)
}

// migrateLocalDriveFilesMaxRetry is the number of retries of one batch of the
// local-to-object-storage migration. A file that fails is recorded and
// skipped inside the batch, so a retry only covers a failure of the batch
// itself (the database or Redis being unreachable).
const migrateLocalDriveFilesMaxRetry = 3

// EnqueueMigrateLocalDriveFiles puts one batch of the local-to-object-storage
// migration of drive files on the queue (#4180).
func (c *Client) EnqueueMigrateLocalDriveFiles(token, afterID string) error {
	body := mustMarshal(MigrateLocalDriveFilesPayload{Token: token, AfterID: afterID})
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(migrateLocalDriveFilesMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeMigrateLocalDriveFiles, body, base...)
}

// EnqueueVerifyMigratedDriveFiles puts one batch of verifying the migrated
// drive files on the queue (#4181). It retries like the migration.
func (c *Client) EnqueueVerifyMigratedDriveFiles(token, afterID string) error {
	body := mustMarshal(MigrateLocalDriveFilesPayload{Token: token, AfterID: afterID})
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(migrateLocalDriveFilesMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeVerifyMigratedDriveFiles, body, base...)
}

// EnqueuePurgeLocalDriveFiles puts one batch of deleting the local copies of
// the verified drive files on the queue (#4182). It retries like the
// migration.
func (c *Client) EnqueuePurgeLocalDriveFiles(token, afterID string) error {
	body := mustMarshal(MigrateLocalDriveFilesPayload{Token: token, AfterID: afterID})
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(migrateLocalDriveFilesMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypePurgeLocalDriveFiles, body, base...)
}

// EnqueueRestoreMigratedDriveFiles puts one batch of moving the migrated
// drive files back to the local storage on the queue (#4183). It retries
// like the migration.
func (c *Client) EnqueueRestoreMigratedDriveFiles(token, afterID string) error {
	body := mustMarshal(MigrateLocalDriveFilesPayload{Token: token, AfterID: afterID})
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(migrateLocalDriveFilesMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeRestoreMigratedDriveFiles, body, base...)
}

// EnqueueCleanupRestoredDriveFileCopies puts one batch of deleting the copies
// left in object storage by moving drive files back on the queue (#4197). It
// retries like the migration.
func (c *Client) EnqueueCleanupRestoredDriveFileCopies(token, afterKey string) error {
	body := mustMarshal(MigrateLocalDriveFilesPayload{Token: token, AfterID: afterKey})
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(migrateLocalDriveFilesMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeCleanupRestoredDriveFileCopies, body, base...)
}

// EnqueueCleanRemoteFiles puts a bulk remote-cache cleanup task on the queue.
//
// Mirrors upstream `QueueService.createCleanRemoteFilesJob`: admin endpoint は
// job を 1 本積んで即座に応答を返し、実際のバッチ削除は worker 側で回す。
//
// 二重起動しても結果は同じ (削除済みの行は次の list に現れない) だが、同じ
// 実体を二重に消しに行くのは無駄なので短い unique window で連打を吸収する。
func (c *Client) EnqueueCleanRemoteFiles() error {
	base := []driver.EnqueueOption{
		driver.WithQueue(ObjectStorageQueueName),
		driver.WithMaxRetry(0),
		driver.WithUnique(1 * time.Minute),
	}
	base = append(base, c.retentionOpts(ObjectStorageQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeCleanRemoteFiles, nil, base...)
}

// EnqueueCleanRemoteNotes puts a remote notes cleaning task on the
// maintenance queue. 重複排除のため UniqueFor を設定。
//
// cron 経由 (Scheduler.Register) と同じ queue に積む。ここが deliver だった
// ため、同じ task が経路によって別 queue に入っていた (#2327)。
func (c *Client) EnqueueCleanRemoteNotes() error {
	base := []driver.EnqueueOption{
		driver.WithQueue(MaintenanceQueueName),
		driver.WithMaxRetry(0),
		driver.WithUnique(6 * time.Hour),
	}
	base = append(base, c.retentionOpts(MaintenanceQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeCleanRemoteNotes, nil, base...)
}

// EnqueueReactionFlush puts a reaction flush task on the maintenance queue.
//
// 30 秒 ticker から呼ばれるため、deliver に積んでいると連合配送用の worker を
// 定期的に奪い、deliver の depth / completed が実際の配送量とずれて auto-scale
// の判断材料が汚れる (#2327)。
func (c *Client) EnqueueReactionFlush() error {
	base := []driver.EnqueueOption{
		driver.WithQueue(MaintenanceQueueName),
		driver.WithMaxRetry(0),
		driver.WithUnique(25 * time.Second),
	}
	base = append(base, c.retentionOpts(MaintenanceQueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeReactionFlush, nil, base...)
}

// deleteAccountMaxRetry is the number of retries of the account cascade
// deletion. 間隔は 1 分から倍々なので、8 回で合わせて約 4 時間になる。論理削除の
// 後はこのジョブだけがデータを消すので、DB の再起動や短い障害では諦めない。
const deleteAccountMaxRetry = 8

// EnqueueDeleteAccount schedules a cascade deletion of the user's
// related rows. A duplicate is dropped while the previous job is waiting,
// running or due for a retry; once it has completed or failed for good,
// deleting the account again queues a new one.
func (c *Client) EnqueueDeleteAccount(payload DeleteAccountPayload) error {
	body := mustMarshal(payload)
	base := []driver.EnqueueOption{
		driver.WithQueue(QueueName),
		driver.WithMaxRetry(deleteAccountMaxRetry),
		driver.WithBackoff(driver.BackoffExponential, time.Minute),
		driver.WithUniqueUntilFinished(),
	}
	base = append(base, c.retentionOpts(QueueName)...)
	return c.inner.Enqueue(context.Background(), TaskTypeDeleteAccount, body, base...)
}

// EnqueueUnfollow schedules a single Unfollow job for the given pair.
// admin/federation/remove-all-following が大量に enqueue する想定で、
// per-pair retry を独立に効かせるため Unique は付けない (同じペアの
// 重複 enqueue は worker 側で冪等吸収)。MaxRetry は federation hook の
// AP delivery 失敗を吸収できる程度に設定。
func (c *Client) EnqueueUnfollow(payload UnfollowPayload) error {
	body := mustMarshal(payload)
	return c.enqueueRelationship(TaskTypeUnfollow, body)
}

// EnqueueFollow schedules a single Follow job for the given pair.
// Misskey TS の relationshipQueue 'follow' job 相当 (#1605)。retry /
// uniqueness の方針は EnqueueUnfollow と同じ。
func (c *Client) EnqueueFollow(payload FollowPayload) error {
	body := mustMarshal(payload)
	return c.enqueueRelationship(TaskTypeFollow, body)
}

// EnqueueBlock schedules a single Block job for the given pair (#1605)。
func (c *Client) EnqueueBlock(payload BlockPayload) error {
	body := mustMarshal(payload)
	return c.enqueueRelationship(TaskTypeBlock, body)
}

// EnqueueUnblock schedules a single Unblock job for the given pair (#1605)。
func (c *Client) EnqueueUnblock(payload UnblockPayload) error {
	body := mustMarshal(payload)
	return c.enqueueRelationship(TaskTypeUnblock, body)
}

// revokeQuoteApprovalBackoff is the base of the exponential retry delay of a
// revocation. 失敗するのは DB か Redis に触れないときなので、戻るのを待つ。
const revokeQuoteApprovalBackoff = time.Minute

// EnqueueRevokeQuoteApproval schedules the delivery of one quote approval
// revocation (#4557).
func (c *Client) EnqueueRevokeQuoteApproval(payload RevokeQuoteApprovalPayload) error {
	body := mustMarshal(payload)
	return c.enqueueRelationship(TaskTypeRevokeQuoteApproval, body,
		driver.WithBackoff(driver.BackoffExponential, revokeQuoteApprovalBackoff))
}

// importResolveBackoff is the base of the exponential retry delay of an
// import-resolve job (5, 10, 20 minutes).
//
// 一時的な失敗は相手のサーバーが落ちているときに出る。すぐに試し直しても同じなので、
// 間隔を空けて、少しの間落ちていた相手なら行を失わずに取り込めるようにする。
// 時間切れになったドメインを覚えている間のジョブは、試行を使わずに後へ回す
// (core/transfer の HostBackoffError → driver.Delay) ので、この回数には数えない。
const importResolveBackoff = 5 * time.Minute

// EnqueueImportResolve schedules one import-resolve job (#4426). 再試行は
// ほかの relationship のジョブと同じ回数で、恒久的な失敗は処理の側が
// 再試行せずに終える。
func (c *Client) EnqueueImportResolve(payload ImportResolvePayload) error {
	body := mustMarshal(payload)
	return c.enqueueRelationship(TaskTypeImportResolve, body,
		driver.WithBackoff(driver.BackoffExponential, importResolveBackoff))
}

// relationshipBackoff is the base of the exponential retry delay of the
// relationship jobs (10, 20, 40 seconds) unless the caller sets its own.
//
// 間隔が無いと、DB や Redis が数秒止まっただけで 3 回の再試行を一瞬で使い切り、
// フォローやブロックの操作が失われる。
const relationshipBackoff = 10 * time.Second

// enqueueRelationship is the shared enqueue path for the per-pair
// relationship jobs (follow / unfollow / block / unblock)。
func (c *Client) enqueueRelationship(taskType string, body []byte, opts ...driver.EnqueueOption) error {
	base := []driver.EnqueueOption{
		driver.WithQueue(RelationshipQueueName),
		driver.WithMaxRetry(3),
		driver.WithBackoff(driver.BackoffExponential, relationshipBackoff),
	}
	base = append(base, c.retentionOpts(RelationshipQueueName)...)
	// caller 指定は後ろに置いて上書きを効かせる (WithProcessIn と WithBackoff)。
	base = append(base, opts...)
	return c.inner.Enqueue(context.Background(), taskType, body, base...)
}

// EnqueueFollowBulk schedules one Follow job per payload. 本家
// QueueService.createFollowJob の addBulk 相当 (#1605)。driver に bulk
// API は無いため逐次 enqueue し、失敗した payload 分のエラーを
// errors.Join で集約して返す (成功分は enqueue 済のまま)。worker 側が
// 冪等吸収するため、エラー時に batch 全体を再実行しても安全。
func (c *Client) EnqueueFollowBulk(payloads []FollowPayload) error {
	var errs []error
	for _, p := range payloads {
		if err := c.EnqueueFollow(p); err != nil {
			errs = append(errs, fmt.Errorf("follow %s->%s: %w", p.FollowerID, p.FolloweeID, err))
		}
	}
	return errors.Join(errs...)
}

// EnqueueUnfollowBulk schedules one Unfollow job per payload. 本家
// QueueService.createUnfollowJob の addBulk 相当 (#1605)。
func (c *Client) EnqueueUnfollowBulk(payloads []UnfollowPayload) error {
	return c.EnqueueUnfollowBulkDelayed(payloads, 0)
}

// EnqueueUnfollowBulkDelayed is EnqueueUnfollowBulk with a processing delay.
//
// 本家 `QueueService.createDelayedUnfollowJob` 相当 (#2420)。アカウント移行の
// 「24 時間後に旧アカウントの following を解除する」に使う。delay <= 0 なら
// 即時 enqueue で EnqueueUnfollowBulk と同じ。
func (c *Client) EnqueueUnfollowBulkDelayed(payloads []UnfollowPayload, delay time.Duration) error {
	var opts []driver.EnqueueOption
	if delay > 0 {
		opts = append(opts, driver.WithProcessIn(delay))
	}
	var errs []error
	for _, p := range payloads {
		body := mustMarshal(p)
		if err := c.enqueueRelationship(TaskTypeUnfollow, body, opts...); err != nil {
			errs = append(errs, fmt.Errorf("unfollow %s->%s: %w", p.FollowerID, p.FolloweeID, err))
		}
	}
	return errors.Join(errs...)
}

// EnqueueBlockBulk schedules one Block job per payload. 本家
// QueueService.createBlockJob の addBulk 相当 (#1605)。
func (c *Client) EnqueueBlockBulk(payloads []BlockPayload) error {
	var errs []error
	for _, p := range payloads {
		if err := c.EnqueueBlock(p); err != nil {
			errs = append(errs, fmt.Errorf("block %s->%s: %w", p.BlockerID, p.BlockeeID, err))
		}
	}
	return errors.Join(errs...)
}

// EnqueueUnblockBulk schedules one Unblock job per payload. 本家
// QueueService.createUnblockJob の addBulk 相当 (#1605)。
func (c *Client) EnqueueUnblockBulk(payloads []UnblockPayload) error {
	var errs []error
	for _, p := range payloads {
		if err := c.EnqueueUnblock(p); err != nil {
			errs = append(errs, fmt.Errorf("unblock %s->%s: %w", p.BlockerID, p.BlockeeID, err))
		}
	}
	return errors.Join(errs...)
}

// Close releases the underlying client connection.
func (c *Client) Close() error { return c.inner.Close() }

// Server is the worker side facade. It registers HandlerFuncs by
// task type and starts/stops the worker loop.
type Server struct {
	inner driver.Server
	// cronRuns は cron の job の実行を記録する (#3050)。nil なら記録しない。
	cronRuns *CronRuns
}

// ServerConfig is kept for backward compatibility with callers that
// pass a Concurrency value via internal/server. The driver itself
// gets its own concrete config (mkqdriver.Config) at construction time.
type ServerConfig struct {
	Concurrency int
}

// NewServer wraps the driver's Server. The driver must already be
// configured with the desired concurrency / queue weights.
func NewServer(d driver.Driver) *Server {
	return &Server{inner: d.Server()}
}

// Handle registers a handler for the given task type.
//
// cron の job は、ここで包んで実行を記録する (#3050)。本体の handler も
// プラグインの handler もここを通る。
func (s *Server) Handle(taskType string, handler driver.HandlerFunc) {
	s.inner.Handle(taskType, s.cronRuns.wrap(taskType, handler))
}

// SetCronRuns wires the recorder of the cron job runs (#3050). Call it before
// any Handle.
func (s *Server) SetCronRuns(c *CronRuns) { s.cronRuns = c }

// Start launches the worker in the background.
func (s *Server) Start() error { return s.inner.Start() }

// Shutdown gracefully stops the worker, waiting for in-flight jobs to finish.
func (s *Server) Shutdown() { s.inner.Shutdown() }
