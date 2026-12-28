package reaction

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync/atomic"
	"time"

	"github.com/elythia-network/elythia/internal/core/cache"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
)

// ReactionCountWriter abstracts the reaction count persistence strategy.
// direct は即時 DB 更新、buffered は Redis にバッファして定期 flush する。
type ReactionCountWriter interface {
	Increment(noteID, reaction string, delta int) error
	// Flush persists all buffered counts to DB. direct 実装では no-op。
	Flush(ctx context.Context) error
	// GetBuffered returns buffered (unflushed) reaction deltas for a note.
	// direct 実装では nil を返す。read merge 時に使用する。
	GetBuffered(ctx context.Context, noteID string) (map[string]int64, error)
	// GetBufferedMany returns buffered deltas keyed by noteID for the
	// given set in a single round-trip (Redis pipeline)。PackNotes 等の
	// batched read で N+1 を回避するために使う (#647)。direct 実装では
	// nil を返す。
	GetBufferedMany(ctx context.Context, noteIDs []string) (map[string]map[string]int64, error)
}

const bufferKeyPrefix = "reaction-buffer:"

// flushScanCount is how many keys one SCAN of a flush looks at. バッファのキーは
// ほかの用途のキーと同じ Redis に混ざるので、小さいと、溜まりが無くてもキーの
// 総数に比例した往復が FlushInterval ごとに走る (#4589)。
const flushScanCount = 1000

// --- Direct (no buffering) ---

type directWriter struct {
	noteRepo repository.NoteRepository
}

// NewDirectWriter returns a writer that updates the DB immediately.
func NewDirectWriter(noteRepo repository.NoteRepository) ReactionCountWriter {
	return &directWriter{noteRepo: noteRepo}
}

func (w *directWriter) Increment(noteID, reaction string, delta int) error {
	return w.noteRepo.IncrementReaction(noteID, reaction, delta)
}

func (w *directWriter) Flush(_ context.Context) error { return nil }

func (w *directWriter) GetBuffered(_ context.Context, _ string) (map[string]int64, error) {
	return nil, nil
}

func (w *directWriter) GetBufferedMany(_ context.Context, _ []string) (map[string]map[string]int64, error) {
	return nil, nil
}

// --- Buffered (Redis → periodic DB flush) ---

type bufferedWriter struct {
	rdb      *redis.Client
	noteRepo repository.NoteRepository
}

// NewBufferedWriter returns a writer that buffers in Redis.
func NewBufferedWriter(rdb *redis.Client, noteRepo repository.NoteRepository) ReactionCountWriter {
	return &bufferedWriter{rdb: rdb, noteRepo: noteRepo}
}

func (w *bufferedWriter) Increment(noteID, reaction string, delta int) error {
	ctx := context.Background()
	return w.rdb.Process(ctx, onceCmd{redis.NewIntCmd(ctx, "hincrby", bufferKeyPrefix+noteID, reaction, delta)})
}

// onceCmd is a command the client sends at most once.
//
// 既定では、応答が届かなかった HINCRBY も client が送り直す。1 回目が当たっていると
// 二重に数えるうえ、最後の失敗だけを見ても、書かれていないとは言い切れない
// (notBuffered)。
type onceCmd struct{ *redis.IntCmd }

// NoRetry implements redis.Cmder.
func (onceCmd) NoRetry() bool { return true }

// notBuffered reports whether err shows that a bufferedWriter.Increment did not
// reach the buffer: no connection was made, or Redis refused the command.
func notBuffered(err error) bool {
	var dial *net.OpError
	var refused redis.Error
	return errors.As(err, &dial) && dial.Op == "dial" ||
		errors.Is(err, redis.ErrPoolTimeout) || errors.Is(err, redis.ErrClosed) ||
		errors.As(err, &refused)
}

// notWritten reports whether err shows that the DB did not take a count, for a
// reason that is expected to go away.
//
// **許可する側で並べる。** 値や権限の失敗 (22 / 23 / 42) は試し直しても同じ結果になり、
// Redis に残り続ける。08 と 40003 は、書かれた後でも返りうる。
func notWritten(err error) bool {
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) || errors.Is(err, driver.ErrBadConn) || pgconn.SafeToRetry(err) {
		return true
	}
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || len(refused.Code) != 5 {
		return false
	}
	switch refused.Code[:2] {
	case "40": // 直列化の失敗・デッドロック
		return refused.Code != "40003"
	case "53", "55", "57": // 資源の不足、ロック、停止・時間切れ
		return true
	}
	return refused.Code == "25006" // 読み取り専用 (主DBの切り替え中)
}

// Flush reads all buffered keys, applies them to DB, and deletes the keys.
// Lua script で HGETALL + DEL をアトミックに実行し、flush 中の Increment
// ロスを防ぐ。
func (w *bufferedWriter) Flush(ctx context.Context) error {
	_, _, err := w.flushAll(ctx, nil)
	return err
}

// flushAll is Flush that also reports how many keys it found, and which of them
// still hold counts the DB did not take. It leaves the keys of skip alone, but
// counts them as found.
func (w *bufferedWriter) flushAll(ctx context.Context, skip map[string]bool) (int, map[string]bool, error) {
	kept := map[string]bool{}
	// SCAN でバッファキーを探す
	var cursor uint64
	var flushed int
	for {
		keys, next, err := w.rdb.Scan(ctx, cursor, bufferKeyPrefix+"*", flushScanCount).Result()
		if err != nil {
			return flushed, kept, fmt.Errorf("reaction flush: scan: %w", err)
		}
		for _, key := range keys {
			if skip[key] {
				flushed++
				continue
			}
			err := w.flushKey(ctx, key)
			if errors.Is(err, errCountsKept) {
				kept[key] = true
			} else if err != nil {
				slog.Error("reaction flush: key failed", "key", key, "error", err)
				continue
			}
			flushed++
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	if flushed > 0 {
		slog.Info("reaction flush: completed", "notes", flushed)
	}
	return flushed, kept, nil
}

// errCountsKept is returned by flushKey when the DB did not take some of the
// counts and they are back in the buffer.
var errCountsKept = errors.New("reaction flush: the DB did not take the counts; they are kept in Redis")

// flushKey atomically reads and deletes one buffer key, then applies
// the deltas to the DB. A delta the DB did not take goes back to the buffer,
// and the error is then errCountsKept.
func (w *bufferedWriter) flushKey(ctx context.Context, key string) error {
	// Lua: HGETALL + DEL をアトミックに実行
	script := redis.NewScript(`
		local data = redis.call('HGETALL', KEYS[1])
		if #data > 0 then
			redis.call('DEL', KEYS[1])
		end
		return data
	`)
	result, err := script.Run(ctx, w.rdb, []string{key}).StringSlice()
	if err != nil {
		if err == redis.Nil {
			return nil
		}
		return err
	}
	if len(result) == 0 {
		return nil
	}

	noteID := key[len(bufferKeyPrefix):]
	deltas := make(map[string]int64, len(result)/2)
	for i := 0; i < len(result)-1; i += 2 {
		var v int64
		if _, err := fmt.Sscanf(result[i+1], "%d", &v); err != nil {
			// 値は mk-go 自身が書いた整数なので、読めないのは破損。0 として
			// 記録すると「増分なし」と区別が付かないので飛ばす。
			continue
		}
		deltas[result[i]] = v
	}

	if len(deltas) > 1 {
		all := make(map[string]int, len(deltas))
		for reaction, delta := range deltas {
			all[reaction] = int(delta)
		}
		err := w.noteRepo.IncrementReactions(noteID, all)
		if err == nil {
			return nil
		}
		var refused *pgconn.PgError
		if !errors.As(err, &refused) {
			// DB に届いたかが分からない。今すぐ 1 種類ずつ書き直すと、応答だけが
			// 失われていたときに全種類を二重に数える。次の flush に任せる。
			slog.Error("reaction flush: DB increment failed; keeping the counts in Redis", "note", noteID, "reactions", len(deltas), "error", err)
			var kept bool
			for reaction, delta := range deltas {
				if w.restore(ctx, key, reaction, delta) {
					kept = true
				}
			}
			if kept {
				return errCountsKept
			}
			return nil
		}
		// DB が断ったので、何も書かれていない。1 種類ずつ書き直す。DB が受け取れない
		// 1 種類のために、ノートの全部の差分が残り続けないようにする。
		slog.Warn("reaction flush: writing the counts together failed; writing them one by one", "note", noteID, "error", err)
	}

	var kept bool
	for reaction, delta := range deltas {
		if err := w.noteRepo.IncrementReaction(noteID, reaction, int(delta)); err != nil {
			slog.Error("reaction flush: DB increment failed; keeping the count in Redis", "note", noteID, "reaction", reaction, "error", err)
			if w.restore(ctx, key, reaction, delta) {
				kept = true
			}
		}
	}
	if kept {
		return errCountsKept
	}
	return nil
}

// restore puts back a delta that flushKey took out of the buffer and could not
// write to the DB, for the next flush to apply. It reports whether it could.
//
// HINCRBY で足すので、その間に溜まった分とも合わさる。DB への書き込みが当たった
// のに応答だけが失われたときは、次の flush がもう一度足して二重に数える。どちらの
// 失敗かは見分けられず、DB が止まっている間の全部の差分を失うほうが害が大きいので、
// 残す側に倒す。
func (w *bufferedWriter) restore(ctx context.Context, key, reaction string, delta int64) bool {
	// flush が打ち切られた後でも戻す。Redis からはもう消してある。
	if err := w.rdb.HIncrBy(context.WithoutCancel(ctx), key, reaction, delta).Err(); err != nil {
		slog.Error("reaction flush: could not put the count back; it is lost", "key", key, "reaction", reaction, "delta", delta, "error", err)
		return false
	}
	return true
}

func (w *bufferedWriter) GetBuffered(ctx context.Context, noteID string) (map[string]int64, error) {
	key := bufferKeyPrefix + noteID
	result, err := w.rdb.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, nil
	}
	deltas := make(map[string]int64, len(result))
	for k, v := range result {
		var n int64
		if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
			continue
		}
		deltas[k] = n
	}
	return deltas, nil
}

// GetBufferedMany batch-fetches buffered deltas for noteIDs via a single
// Redis pipeline of HGETALL calls. 空 / 不在の note は結果 map に含めない。
// noteIDs が空または nil なら nil を返す。
func (w *bufferedWriter) GetBufferedMany(ctx context.Context, noteIDs []string) (map[string]map[string]int64, error) {
	if len(noteIDs) == 0 {
		return nil, nil
	}
	pipe := w.rdb.Pipeline()
	cmds := make(map[string]*redis.MapStringStringCmd, len(noteIDs))
	for _, id := range noteIDs {
		if id == "" {
			continue
		}
		if _, dup := cmds[id]; dup {
			continue
		}
		cmds[id] = pipe.HGetAll(ctx, bufferKeyPrefix+id)
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, fmt.Errorf("reaction GetBufferedMany: pipeline exec: %w", err)
	}
	out := make(map[string]map[string]int64, len(cmds))
	for id, cmd := range cmds {
		result, err := cmd.Result()
		if err != nil {
			// 個別 key error は warn 相当、batch を投げ捨てるほどでない。
			continue
		}
		if len(result) == 0 {
			continue
		}
		deltas := make(map[string]int64, len(result))
		for k, v := range result {
			var n int64
			if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
				continue
			}
			deltas[k] = n
		}
		out[id] = deltas
	}
	return out, nil
}

// MergeReactions merges buffered deltas into a note's existing reactions
// JSON (map[string]float64 from JSON unmarshal). Returns the merged JSON.
func MergeReactions(reactionsJSON []byte, buffered map[string]int64) []byte {
	if len(buffered) == 0 {
		return reactionsJSON
	}
	var reactions map[string]float64
	if len(reactionsJSON) > 0 {
		_ = json.Unmarshal(reactionsJSON, &reactions)
	}
	if reactions == nil {
		reactions = make(map[string]float64)
	}
	for k, v := range buffered {
		reactions[k] += float64(v)
		if reactions[k] <= 0 {
			delete(reactions, k)
		}
	}
	out, _ := json.Marshal(reactions)
	return out
}

// --- Switchable (follows meta.enableReactionsBuffering at runtime) ---

// FlushInterval is how often the queue role enqueues a reaction flush.
const FlushInterval = 30 * time.Second

// BufferDrainWindow is how long a SwitchableWriter keeps merging and flushing
// the Redis buffer after buffering was turned off (or at startup with buffering
// off).
//
// **meta のキャッシュの期限より長くする。** 無効の通知を取りこぼしたプロセスは、
// meta のキャッシュが切れて tick が読み直すまで (最大 MetaCacheTTL +
// FlushInterval) 溜め続ける。窓がそれより先に閉じると、そのプロセスが溜めた分を
// 他のプロセスが移さずに DB へ書き、順序が崩れる。さらに flush が数回回る分の
// 余裕を足す。窓の内の flush がまだ残りを見つけたら、窓を延ばす (Flush)。
const BufferDrainWindow = repository.MetaCacheTTL + 3*FlushInterval

// SwitchableWriter chooses between the direct and the buffered writer on every
// call, so meta.enableReactionsBuffering can change without rebuilding the
// server (#3663).
//
// 切り替えの途中の扱い:
//   - 1 回の Increment は、そのときの設定に従ってどちらか一方へだけ書く。
//     もう一方へ書くのは、書かれていないことが確かなときだけなので、二重に
//     足すことはない
//   - 有効 → 無効: Redis に溜まった分は消さない。無効にしてから
//     BufferDrainWindow の間は、読みも溜まった分を足し、queue の役割の
//     ticker も flush を積み続ける (NeedsFlush)
//   - **窓の内で DB へ直接書くときは、先にその note の溜まった分を DB へ移す。**
//     DB の数は 0 未満にならない (IncrementReaction は 0 以下で key を消す)
//     ので、溜まった +1 より先に取り消しの -1 を DB へ書くと -1 が消え、後の
//     flush の +1 だけが残って数が 1 つ多いまま固まる。移してから書けば、
//     DB へ当たる順序が付けた順・取り消した順と同じになる。DB が受け取らずに
//     バッファへ戻したときは、直接は書かずにバッファへ足す。ただし周期の
//     flush が同じ key を Redis から消して DB へ足すまでの間 (1 回の UPDATE の
//     間) に取り消しが来ると、移す分がもう無く、順序は保証できない。複数の
//     プロセスにまたがって閉じる手段 (DB と Redis をまたぐロック) の重さに
//     見合わないので許している
//   - Flush は設定に関わらず Redis のバッファを DB へ移す (key ごとに
//     HGETALL + DEL を原子的に行うので、複数のプロセスが同時に Flush しても
//     二重に足さない)。無効のときの Flush が残りを見つけたら、その Flush を
//     実行したプロセスの窓を延ばす。
//     queue の遅れや、通知を取りこぼして溜め続けるプロセスがあっても、
//     残りが無くなるまで flush を積み続けるため
//   - 無効 → 有効: 以後の Increment が Redis へ行く。前に DB へ書いた分は
//     そのまま
//
// 本家は有効 → 無効の metaUpdated を受けたプロセスがすぐに bake する。
// ここではすぐには移さず、次の flush (最大 FlushInterval 後) か、その note への
// 次の書き込みで移す。その間も読みには溜まった分を足す。
type SwitchableWriter struct {
	direct    ReactionCountWriter
	buffered  *bufferedWriter
	buffering atomic.Bool
	// drainUntil は、溜まった分を読みに足し flush を積み続ける期限 (UnixNano)。
	drainUntil atomic.Int64
	// leftUntil は、無効の間に Redis へ足した分を知らせる期限 (UnixNano、HasLeftCounts)。
	leftUntil atomic.Int64
	// former は、以前の版がバッファを書いていた Redis (DrainFormerBuffer)。
	// 接続先が同じなら nil。formerUntil は flush がそこも見る期限 (UnixNano)。
	former      *bufferedWriter
	formerUntil atomic.Int64
	now         func() time.Time
}

// NewSwitchableWriter returns a writer that starts in the given mode.
//
// 無効で始めるときも BufferDrainWindow の間は Redis のバッファを見る。前の
// プロセスや世代が有効のまま溜めた分を、無効にしてから flush する前に
// 作り直したときに取り残さないため。
func NewSwitchableWriter(rdb *redis.Client, noteRepo repository.NoteRepository, buffering bool) *SwitchableWriter {
	w := &SwitchableWriter{
		direct:   NewDirectWriter(noteRepo),
		buffered: &bufferedWriter{rdb: rdb, noteRepo: noteRepo},
		now:      time.Now,
	}
	w.buffering.Store(buffering)
	if !buffering {
		w.extendDrain()
	}
	return w
}

// DrainFormerBuffer makes the flushes also move the counts left in rdb, the
// Redis where the buffer used to be. It does nothing when rdb is the Redis the
// writer already uses. Call it once while wiring, before the writer is used.
//
// 以前の版は redisForReactions を読まず、バッファを既定の Redis に書いていた
// (#4578)。更新の時点でそこに残った差分を、新しい接続先だけを見て取り残さない。
// 見るのは起動から BufferDrainWindow の間で、残りを見つけるたびに延ばす (版の違う
// プロセスが並んで動く間は、古い版が書き続ける)。読みには足さない。足すと、別の
// 書き方で同じ Redis を指している設定では、同じ差分を 2 回数えて見せる。
func (w *SwitchableWriter) DrainFormerBuffer(rdb *redis.Client) {
	if cache.SameRedis(rdb, w.buffered.rdb) {
		return
	}
	w.former = &bufferedWriter{rdb: rdb, noteRepo: w.buffered.noteRepo}
	w.extendFormer()
}

func (w *SwitchableWriter) extendFormer() {
	w.formerUntil.Store(w.now().Add(BufferDrainWindow).UnixNano())
}

// drainsFormer reports whether the former Redis may still hold counts.
func (w *SwitchableWriter) drainsFormer() bool {
	return w.former != nil && w.now().UnixNano() < w.formerUntil.Load()
}

func (w *SwitchableWriter) extendDrain() {
	w.drainUntil.Store(w.now().Add(BufferDrainWindow).UnixNano())
}

// SetBuffering switches the mode. 有効 → 無効のときだけ、溜まった分を移す期限を
// 延ばす。同じ値を何度渡してもよい (metaUpdated は自プロセスの更新でも届き、
// queue の ticker も毎回読み直す)。
func (w *SwitchableWriter) SetBuffering(on bool) {
	if was := w.buffering.Swap(on); was && !on {
		w.extendDrain()
	}
}

// SkipStartupDrain makes a writer that started with buffering off stop looking
// at the Redis of the buffer. Call it when that Redis does not answer at
// startup, before the writer is used. Turning buffering on and off again, or
// the next start, looks at it again.
//
// 繋がらない Redis を見続けると、期限までの間、ノートを返すたびとリアクションの
// たびに接続を待つ。
func (w *SwitchableWriter) SkipStartupDrain() {
	if !w.buffering.Load() {
		w.drainUntil.Store(0)
	}
}

// Buffering reports whether increments currently go to Redis.
func (w *SwitchableWriter) Buffering() bool {
	return w.buffering.Load()
}

// NeedsFlush reports whether the Redis buffer may hold counts: buffering is on,
// or it was turned off less than BufferDrainWindow ago (extended while flushes
// keep finding counts).
func (w *SwitchableWriter) NeedsFlush() bool {
	return w.buffering.Load() || w.now().UnixNano() < w.drainUntil.Load()
}

// Increment writes to the writer of the current mode. While draining, it first
// moves the note's buffered counts to the DB so that the DB sees the increments
// in order. When the write certainly did not happen it goes to the other writer
// (#4621); when that is not known the error is returned, because writing again
// could count twice.
func (w *SwitchableWriter) Increment(noteID, reaction string, delta int) error {
	if w.buffering.Load() {
		err := w.buffered.Increment(noteID, reaction, delta)
		if err == nil || !notBuffered(err) {
			return err
		}
		// Redis に残っている +1 より先に取り消しの -1 が当たると、その -1 は消える。
		// 確かめる先の Redis に書けないので避けられず、増減を失うよりはよい (#4621)。
		if directErr := w.direct.Increment(noteID, reaction, delta); directErr != nil {
			return errors.Join(err, directErr)
		}
		return nil
	}
	if w.drainsFormer() && !w.moveBeforeDirectWrite(w.former, noteID) {
		w.extendFormer()
		return w.incrementAfterKept(noteID, reaction, delta)
	}
	if w.NeedsFlush() && !w.moveBeforeDirectWrite(w.buffered, noteID) {
		return w.incrementAfterKept(noteID, reaction, delta)
	}
	err := w.direct.Increment(noteID, reaction, delta)
	if err == nil || !notWritten(err) {
		return err
	}
	bufferErr := w.buffered.Increment(noteID, reaction, delta)
	if bufferErr == nil || !notBuffered(bufferErr) {
		// 書けたときだけ窓を延ばす。繋がらない Redis で延ばすと、窓の間、ノートを返す
		// たびに接続を待つ (SkipStartupDrain)。
		w.extendDrain()
		w.markLeftCounts()
	}
	if bufferErr != nil {
		return errors.Join(err, bufferErr)
	}
	return nil
}

// leftCountsWindow is how long HasLeftCounts reports counts, a few ticks of the
// flush loop.
const leftCountsWindow = 2 * time.Minute

// HasLeftCounts reports whether this process put counts in Redis recently while
// buffering was off.
//
// flush を積むのは queue の役割だけで、そのプロセスは自分の窓しか見ない。web だけの
// プロセスが溜めた分は、知らせないと誰も移さない (#4621)。**1 回で済ませない。** 積んだ
// flush が重複として捨てられるか失敗すると、溜めた分を見つけた人がいないまま終わる。
func (w *SwitchableWriter) HasLeftCounts() bool {
	return w.now().UnixNano() < w.leftUntil.Load()
}

func (w *SwitchableWriter) markLeftCounts() {
	w.leftUntil.Store(w.now().Add(leftCountsWindow).UnixNano())
}

// incrementAfterKept adds the delta to the buffer although buffering is off,
// because older counts of the note are still waiting there.
//
// DB へ直接書くと、残っている +1 より先に取り消しの -1 が当たって消え、後から
// +1 だけが足される。以前の接続先に残ったときも、今の接続先へ足す。flush は
// 以前の接続先を先に移すので、付けた順のまま当たる。
func (w *SwitchableWriter) incrementAfterKept(noteID, reaction string, delta int) error {
	w.extendDrain()
	w.markLeftCounts()
	return w.buffered.Increment(noteID, reaction, delta)
}

// moveBeforeDirectWrite moves the counts of the note in from to the DB. It
// returns false when the DB did not take them and they are still in from.
func (w *SwitchableWriter) moveBeforeDirectWrite(from *bufferedWriter, noteID string) bool {
	err := from.flushKey(context.Background(), bufferKeyPrefix+noteID)
	if errors.Is(err, errCountsKept) {
		return false
	}
	if err != nil {
		// 移せなくても書き込みは止めない (リアクション自体は成立している)。
		// 残った分は後の flush が移す。
		slog.Warn("reaction: moving the buffered counts before a direct write failed", "note", noteID, "err", err)
	}
	return true
}

// Flush moves the Redis buffer to the DB whatever the current mode is.
//
// 無効でも移す。設定を見て飛ばすと、有効の間に溜まった分が Redis に残り続ける
// (#1780)。無効のときに残りを見つけたら窓を延ばす。
func (w *SwitchableWriter) Flush(ctx context.Context) error {
	// 以前の接続先を先に移す。そこの +1 より新しい側の -1 を先に DB へ書くと、
	// DB は 0 未満を覚えないので数が 1 つ多く残る。
	// 同じ理由で、以前の側に残った note は、今の側もこの回は移さない。
	var former int
	var formerKept map[string]bool
	var formerErr error
	if w.drainsFormer() {
		if former, formerKept, formerErr = w.former.flushAll(ctx, nil); former > 0 {
			w.extendFormer()
		}
	}
	n, _, err := w.buffered.flushAll(ctx, formerKept)
	// 延ばすのは残りを見つけたときだけ。SCAN の失敗では延ばさない (次の tick が
	// 試し直す)。延ばすと、Redis が落ちている間ずっと窓が閉じず、無効なのに
	// 書き込みと読みのたびに落ちた Redis を引く。
	if !w.buffering.Load() && n+former > 0 {
		w.extendDrain()
	}
	return errors.Join(formerErr, err)
}

// SetClock replaces the clock used for the drain window. Intended for tests.
func (w *SwitchableWriter) SetClock(now func() time.Time) {
	w.now = now
}

// GetBuffered returns the unflushed counts while the buffer may hold some.
func (w *SwitchableWriter) GetBuffered(ctx context.Context, noteID string) (map[string]int64, error) {
	if !w.NeedsFlush() {
		// 無効のまま期限を過ぎたら Redis を引かない (読むたびの往復を増やさない)。
		return nil, nil
	}
	return w.buffered.GetBuffered(ctx, noteID)
}

// GetBufferedMany is the batched GetBuffered.
func (w *SwitchableWriter) GetBufferedMany(ctx context.Context, noteIDs []string) (map[string]map[string]int64, error) {
	if !w.NeedsFlush() {
		return nil, nil
	}
	return w.buffered.GetBufferedMany(ctx, noteIDs)
}
