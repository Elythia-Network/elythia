package processors

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/repository"
)

// CleanRemoteNotesCursorKey is the Redis key (after the instance prefix)
// holding the cleaning cursor. upstream と同じ名前なので、TS と入れ替えても
// 同じ位置から続く。
const CleanRemoteNotesCursorKey = "cleanRemoteNotes:cursor"

// CursorStore persists the cleaning cursor across runs.
type CursorStore interface {
	// Get returns the stored cursor, or "" when none is stored.
	Get(ctx context.Context) (string, error)
	Set(ctx context.Context, cursor string) error
	Del(ctx context.Context) error
}

// RedisCursorStore is a CursorStore on a single Redis key.
type RedisCursorStore struct {
	Client *redis.Client
	Key    string
}

// Get implements CursorStore.
func (s RedisCursorStore) Get(ctx context.Context) (string, error) {
	v, err := s.Client.Get(ctx, s.Key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return v, err
}

// Set implements CursorStore.
func (s RedisCursorStore) Set(ctx context.Context, cursor string) error {
	return s.Client.Set(ctx, s.Key, cursor, 0).Err()
}

// Del implements CursorStore.
func (s RedisCursorStore) Del(ctx context.Context) error {
	return s.Client.Del(ctx, s.Key).Err()
}

// CleanRemoteNotesConfig holds the settings for the cleaning job.
type CleanRemoteNotesConfig struct {
	Enabled              bool
	ExpiryDays           int
	MaxProcessingMinutes int
}

// CleanRemoteNotesProcessor handles the periodic remote notes cleaning task.
type CleanRemoteNotesProcessor struct {
	noteRepo repository.NoteRepository
	// cfg は毎回読み直す。**起動時に固定すると、運営者が管理画面で止めても
	// プロセスを再起動するまで削除が走り続ける** — 不可逆な操作に対する唯一の
	// 停止手段が効かない。姉妹ジョブ (`orphan_user_cleanup.go`) は同じ理由で
	// 既にこの形になっている。upstream もループの各反復で再評価する。
	cfg func() CleanRemoteNotesConfig
	// cutoffID は、期限の時刻の ID を設定の ID の方式で作る。**aidx に固定しない** —
	// ほかの方式のサーバーでは、どの ID も aidx の形の期限より前に並び、保持日数に
	// 関係なく全部が期限切れに見える。upstream も採番と同じ生成器で作る。
	cutoffID CutoffIDFunc
	// now is the clock. テストで時間切れを起こすために差し替える。
	now func() time.Time
	// cursor はジョブをまたいで走査位置を持つ (#17957)。nil なら 1 回の実行の
	// 中だけで前に進む。
	cursor CursorStore
	// index は、消したノートを検索の索引から外す。nil なら何もしない。
	index NoteIndexRemover
}

// NoteIndexRemover drops deleted notes from the full-text search index.
type NoteIndexRemover interface {
	OnNotesDeleted(ids []string)
}

// SetNoteIndexRemover makes the processor remove the notes it deletes from the
// search index. 本家の掃除は索引に触らず、消したノートの文書が残る。残ると、
// 検索が消えたノートの id を引いて、1 ページの件数を減らす。
func (p *CleanRemoteNotesProcessor) SetNoteIndexRemover(r NoteIndexRemover) {
	p.index = r
}

// SetCursorStore makes the processor resume from where the previous run
// stopped.
//
// **カーソルを保存しないと、消せないツリーを毎回最初から読み直す。**
// maxProcessingMinutes で打ち切られる規模の instance では、毎晩同じ先頭部分を
// 見て終わり、その後ろに一度も届かない (upstream 2026.9.1 #17957)。
func (p *CleanRemoteNotesProcessor) SetCursorStore(s CursorStore) {
	p.cursor = s
}

// NewCleanRemoteNotesProcessor creates the processor. cutoffID makes the id
// notes expire at, under the configured id method (see CutoffIDFunc); with a
// nil cutoffID the job deletes nothing.
func NewCleanRemoteNotesProcessor(noteRepo repository.NoteRepository, cutoffID CutoffIDFunc, cfg func() CleanRemoteNotesConfig) *CleanRemoteNotesProcessor {
	if cfg == nil {
		cfg = func() CleanRemoteNotesConfig { return CleanRemoteNotesConfig{} }
	}
	return &CleanRemoteNotesProcessor{noteRepo: noteRepo, cutoffID: cutoffID, cfg: cfg}
}

// Handle implements driver.HandlerFunc. バッチ削除を maxProcessingMinutes の
// 範囲で繰り返し実行する。100件/バッチで DB 負荷を平準化。
func (p *CleanRemoteNotesProcessor) Handle(ctx context.Context, _ driver.Task) error {
	cfg := p.cfg()
	if !cfg.Enabled {
		slog.Debug("clean-remote-notes: disabled, skipping")
		return nil
	}

	if p.cutoffID == nil {
		// 期限の ID を作れないまま回すと、消してよい範囲が決まらない。不可逆な
		// 削除なので、何もしない側へ倒す。
		slog.Error("clean-remote-notes: no cutoff id function, skipping")
		return nil
	}

	expiryDays := cfg.ExpiryDays
	if expiryDays <= 0 {
		expiryDays = 90
	}
	maxDuration := time.Duration(cfg.MaxProcessingMinutes) * time.Minute
	if maxDuration <= 0 {
		maxDuration = 60 * time.Minute
	}

	now := p.now
	if now == nil {
		now = time.Now
	}
	deadline := now().Add(maxDuration)
	const batchSize = 100
	var totalDeleted int64

	// **Redis が読めなくても先頭から始めるだけで、不整合は起きない** (upstream と同じ)。
	cursor := ""
	if p.cursor != nil {
		c, err := p.cursor.Get(ctx)
		if err != nil {
			slog.Warn("clean-remote-notes: cannot read the cursor, starting from the beginning", "error", err)
		} else {
			cursor = c
		}
	}
	// ジョブのログ (Load logs) に書く文と場面は upstream の
	// CleanRemoteNotesProcessorService に揃える (#3551)。Elythia に無い処理の行
	// (進捗の見込みの警告、statement timeout での件数の調整と飛ばした ID、
	// 一時的な削除の失敗の集計) と、時間切れの行の末尾の進捗 (%) は書かない。
	// 期限より新しいカーソルは、repository が捨てて先頭から読み直すので、
	// そのときは「再開した」と書かない (upstream も同じ条件で書く)。
	if first, ok := p.cutoffAt(now(), expiryDays); ok && cursor != "" && cursor < first {
		driver.JobLog(ctx, fmt.Sprintf("Resuming from the cursor left by a previous run: %s", cursor))
	}
	// 止まった理由を持つ。ループを抜けた後に時計を読み直して判定すると、
	// 無効化や取り消しで止まったときにも「時間切れ」と書きうる。
	timedOut := false

	for {
		// 取り消しと無効化を先に見る。どれかで止めたときに時計が期限を
		// 過ぎていても、止めた理由は時間切れではない。
		if ctx.Err() != nil {
			break
		}
		// **各反復で有効/無効を読み直す。** 実行中に運営者が止めたら、そこで
		// 止まる (upstream の CleanRemoteNotesProcessorService と同じ)。
		if !p.cfg().Enabled {
			slog.Info("clean-remote-notes: disabled during run, stopping")
			break
		}
		if !now().Before(deadline) {
			timedOut = true
			break
		}
		batchBeginAt := now()
		// 期限はバッチごとに作り直す (長く回る間に期限を迎えたノートも拾う)。
		cutoff, ok := p.cutoffAt(batchBeginAt, expiryDays)
		if !ok {
			slog.Error("clean-remote-notes: cannot make a cutoff id in the past, stopping", "expiryDays", expiryDays)
			break
		}
		deletedIDs, scanned, lastRootID, err := p.noteRepo.DeleteExpiredRemoteNotesAfter(cutoff, batchSize, cursor)
		if err != nil {
			slog.Error("clean-remote-notes: batch delete failed", "error", err)
			return err
		}
		deleted := int64(len(deletedIDs))
		totalDeleted += deleted
		if p.index != nil && deleted > 0 {
			p.index.OnNotesDeleted(deletedIDs)
		}
		// 件数は実際に消した行 (子を含む)。upstream は同じ文で、削除の候補に
		// した行の数 (消せなかった行を含む) を書く。何も見なかったバッチでは
		// 書かない (upstream も空のバッチでは「No more notes」だけを書く)。
		if scanned > 0 {
			driver.JobLog(ctx, fmt.Sprintf("Deleted %d notes; %dms", deleted, now().Sub(batchBeginAt).Milliseconds()))
		}
		// **判定は見た根の数で行う。** 消した行数 (子を含む) と比べると単位が
		// 合わず、消せないツリーが並んだところで打ち切ってしまう。
		if scanned < batchSize {
			// 末尾まで来たので、次回は先頭から。クリップやお気に入りを外されて
			// 後から消せるようになったノートを拾い直すため (upstream と同じ)。
			p.storeCursor(ctx, "")
			driver.JobLog(ctx, "No more notes to clean. The next run will start from the beginning.")
			break
		}
		cursor = lastRootID
		// **バッチごとに保存する。** 時間切れで打ち切られても、そこまでの
		// 前進が次回に引き継がれる。
		p.storeCursor(ctx, cursor)
		// I/O 平準化のため短い sleep を挟む
		time.Sleep(500 * time.Millisecond)
	}

	if timedOut {
		driver.JobLog(ctx, fmt.Sprintf("Reached maximum duration of %dms, stopping... (last cursor: %s)", maxDuration.Milliseconds(), cursor))
	}
	if counted(ctx, totalDeleted) {
		slog.Info("clean-remote-notes: completed", "deleted", totalDeleted)
	}
	return nil
}

// cutoffAt returns the id notes expire at when the clock reads at, or false
// when no cutoff in the past can be made.
//
// **期限は日付の計算で作る (time.Duration を経由しない)。** Duration は int64 の
// ナノ秒で、約 292 年 (106751 日) を超えるとあふれて負になり、期限が未来を指す。
// 未来の期限の ID はどのノートよりも後ろに並ぶので、「事実上消さない」つもりの
// 大きな保持日数で、保護されていないリモートノートが全部消えた。
// 期限が今より前にならないときは、原因が何であれ何も消さない
// (upstream の IdService は、未来の時刻を今へ丸める)。
func (p *CleanRemoteNotesProcessor) cutoffAt(at time.Time, expiryDays int) (string, bool) {
	expireAt := at.UTC().AddDate(0, 0, -expiryDays)
	if !expireAt.Before(at) {
		return "", false
	}
	cutoff := p.cutoffID(expireAt)
	return cutoff, cutoff != ""
}

// storeCursor saves (or with "" clears) the cursor. 失敗しても次回が先頭から
// 始まるだけなので、ログに残して続ける。
func (p *CleanRemoteNotesProcessor) storeCursor(ctx context.Context, cursor string) {
	if p.cursor == nil {
		return
	}
	var err error
	if cursor == "" {
		err = p.cursor.Del(ctx)
	} else {
		err = p.cursor.Set(ctx, cursor)
	}
	if err != nil {
		slog.Warn("clean-remote-notes: cannot save the cursor", "error", err)
	}
}
