// Package relayhealth records what each subscribed relay delivers to this
// server and reads it back, so a relay that stopped delivering is noticed
// (#3059).
//
// リレーの行は申請の状態しか持たず、実際に届いているかが分からなかった。
// inbox の処理が署名を確かめた後にリレーからの受信を数え、メモリでまとめて
// 30 秒ごとに Redis の日ごとのハッシュへ足す (deliveryhealth の種別ごとの数と
// 同じ形)。最後に受け取った時刻もリレーごとに持つ。
package relayhealth

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/elythia-network/elythia/internal/core/relay"
	"github.com/elythia-network/elythia/internal/model"
)

const (
	// Days is how many UTC days are read, today included.
	Days = 8
	// dayTTL keeps a day's hash for a day longer than the oldest day read.
	dayTTL = (Days + 1) * 24 * time.Hour
	// StaleAfter is how long an accepted relay may deliver nothing before it
	// counts as stopped. 小さいリレーはもともと流量が少ないので、長めに取る。
	StaleAfter = 7 * 24 * time.Hour
	// DefaultFlushInterval is how often the counts reach Redis.
	DefaultFlushInterval = 30 * time.Second
	// maxCells bounds the relay x kind cells kept between two flushes. リレーは
	// 数個、種別は十数個なので、普通は届かない。
	maxCells = 1024
	// maxFieldsPerDay bounds the fields of a day's hash. 1 回の書き込みの上限
	// (maxCells) だけでは、種別の名前を変えて送り続ける相手で 1 日のハッシュが
	// 伸び続ける。超えたら新しい行は書かずに dropped へ回す。既にある行には
	// 足し続ける (1 つのリレーが上限を埋めても、ほかのリレーの内訳を止めない)。
	// 最後に受け取った時刻も書く。
	maxFieldsPerDay = 5000
	// fieldSep separates the relay ID and the kind in a hash field. ID は
	// aidx、種別は英数字と "/" なので、どちらも "|" を含まない。
	fieldSep = "|"
)

type cell struct {
	relay string
	kind  string
}

// Service counts the receipts in memory and flushes them to the Store.
type Service struct {
	store    *Store
	interval time.Duration
	now      func() time.Time

	mu      sync.Mutex
	counts  map[cell]int64
	last    map[string]time.Time
	dropped int64

	runMu  sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewService returns a Service flushing to store every interval (<= 0 uses
// DefaultFlushInterval). store may be nil (no Redis): counts are dropped.
func NewService(store *Store, interval time.Duration) *Service {
	if interval <= 0 {
		interval = DefaultFlushInterval
	}
	return &Service{store: store, interval: interval, now: time.Now}
}

// RecordReceipt counts one activity of kind delivered by the relay relayID.
//
// **hot path なので Redis を叩かない。** 失敗もしない (観測のために受信を落とさない)。
func (s *Service) RecordReceipt(relayID, kind string) {
	if s == nil || relayID == "" {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = make(map[cell]int64)
		s.last = make(map[string]time.Time)
	}
	c := cell{relay: relayID, kind: kind}
	if _, ok := s.counts[c]; !ok && len(s.counts) >= maxCells {
		s.dropped++
	} else {
		s.counts[c]++
	}
	s.last[relayID] = now
}

func (s *Service) drain() (map[cell]int64, map[string]time.Time, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts, last, dropped := s.counts, s.last, s.dropped
	s.counts, s.last, s.dropped = nil, nil, 0
	return counts, last, dropped
}

// Start records when the counting started and launches the flush loop.
// 二重の呼び出しは何もしない。
func (s *Service) Start(ctx context.Context) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.cancel != nil {
		return
	}
	if err := s.store.MarkTrackingStarted(ctx); err != nil {
		slog.Warn("relayhealth: could not record when tracking started", "err", err)
	}
	loopCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		tick := time.NewTicker(s.interval)
		defer tick.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-tick.C:
				s.flush(loopCtx)
			}
		}
	}()
}

// Stop stops the loop and flushes what is left.
func (s *Service) Stop(ctx context.Context) {
	s.runMu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.runMu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	s.wg.Wait()
	s.flush(ctx)
}

// flush は先に取り出す。Redis が落ちている間ため込むと、復旧時に大きな
// 書き込みになり、メモリも伸びる。落とす方を選ぶ (観測のための数)。
func (s *Service) flush(ctx context.Context) {
	counts, last, dropped := s.drain()
	if len(counts) == 0 && len(last) == 0 && dropped == 0 {
		return
	}
	if err := s.store.Flush(ctx, counts, last, dropped); err != nil {
		slog.Warn("relayhealth: flush failed", "relays", len(last), "err", err)
	}
}

// Store reads and writes the receipts in Redis.
type Store struct {
	rdb    redis.UniversalClient
	prefix string
	now    func() time.Time
}

// NewStore returns a Store using keys under prefix (the configured Redis key
// prefix). It returns nil when rdb is nil; a nil Store does nothing.
func NewStore(rdb redis.UniversalClient, prefix string) *Store {
	if rdb == nil {
		return nil
	}
	return &Store{rdb: rdb, prefix: prefix, now: time.Now}
}

func (s *Store) dayKey(t time.Time) string {
	return s.prefix + "relay:recv:" + t.UTC().Format(time.DateOnly)
}
func (s *Store) lastKey() string     { return s.prefix + "relay:lastReceived" }
func (s *Store) acceptedKey() string { return s.prefix + "relay:acceptedAt" }
func (s *Store) trackingKey() string { return s.prefix + "relay:trackingSince" }

// droppedField holds the counts of a day dropped over the per-flush cap.
const droppedField = "dropped"

// MarkTrackingStarted records the first time a process started counting.
// 記録を始める前に届いていたかは分からないので、止まったかはこの時刻から数える。
func (s *Store) MarkTrackingStarted(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.rdb.SetNX(ctx, s.trackingKey(), s.now().UTC().Format(time.RFC3339Nano), 0).Err()
}

// MarkAccepted records when the relay relayID was accepted. 承認された直後の
// リレーを、まだ何も届いていないことで止まったと判定しないため。
func (s *Store) MarkAccepted(ctx context.Context, relayID string) error {
	if s == nil {
		return nil
	}
	return s.rdb.HSet(ctx, s.acceptedKey(), relayID, s.now().UTC().Format(time.RFC3339Nano)).Err()
}

// Flush adds counts to today's hash and records the last receipt times.
func (s *Store) Flush(ctx context.Context, counts map[cell]int64, last map[string]time.Time, dropped int64) error {
	if s == nil {
		return nil
	}
	key := s.dayKey(s.now())
	// 1 日の行が上限に達していたら、既にある行にだけ足し、新しい行の分は
	// dropped へ回す。読めないときは書く側に倒す (観測のために書き込みを止めない)。
	var exists map[string]bool
	if n, err := s.rdb.HLen(ctx, key).Result(); err == nil && n >= maxFieldsPerDay {
		exists = s.existingFields(ctx, key, counts)
	}
	pipe := s.rdb.Pipeline()
	for c, n := range counts {
		if n <= 0 {
			continue
		}
		field := c.relay + fieldSep + c.kind
		if exists != nil && !exists[field] {
			dropped += n
			continue
		}
		pipe.HIncrBy(ctx, key, field, n)
	}
	if dropped > 0 {
		pipe.HIncrBy(ctx, key, droppedField, dropped)
	}
	pipe.Expire(ctx, key, dayTTL)
	for id, t := range last {
		// プロセスが複数あると前後しうるが、30 秒の幅なので比べずに上書きする。
		pipe.HSet(ctx, s.lastKey(), id, t.UTC().Format(time.RFC3339Nano))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("relayhealth: flush: %w", err)
	}
	return nil
}

// existingFields reports which of the cells' fields are in the hash key. 読め
// なければ、どれも無いものとして扱う (上限に達した日に新しい行を増やさない)。
func (s *Store) existingFields(ctx context.Context, key string, counts map[cell]int64) map[string]bool {
	fields := make([]string, 0, len(counts))
	for c := range counts {
		fields = append(fields, c.relay+fieldSep+c.kind)
	}
	out := make(map[string]bool, len(fields))
	if len(fields) == 0 {
		return out
	}
	vals, err := s.rdb.HMGet(ctx, key, fields...).Result()
	if err != nil {
		return out
	}
	for i, v := range vals {
		if v != nil {
			out[fields[i]] = true
		}
	}
	return out
}

// KindCount is the receipts of one activity kind.
type KindCount struct {
	Kind  string
	Count int64
}

// Day is the receipts of one relay on one UTC day.
type Day struct {
	Date   string
	Counts []KindCount
}

// RelayStatus is a relay with what it delivered.
type RelayStatus struct {
	Relay *model.Relay
	// LastReceivedAt is nil when nothing was received since tracking started.
	LastReceivedAt *time.Time
	// AcceptedAt is when the subscription was last accepted, if recorded.
	AcceptedAt *time.Time
	// Days are today first, then the previous days.
	Days []Day
	// Stale reports an accepted relay that delivered nothing for StaleAfter
	// since the last receipt (or since it was accepted or tracking started).
	Stale bool
}

// Report is what Statuses returns.
type Report struct {
	// TrackingSince is when counting started, or nil when no process has
	// started counting yet.
	TrackingSince *time.Time
	// Dropped is the receipts of the read days dropped over the per-flush cap.
	Dropped int64
	Relays  []RelayStatus
}

// Statuses reads what each of relays delivered.
func (s *Store) Statuses(ctx context.Context, relays []*model.Relay) (Report, error) {
	if s == nil {
		return Report{}, nil
	}
	now := s.now().UTC()
	days := make([]string, Days)
	dayCmds := make([]*redis.MapStringStringCmd, Days)
	var lastCmd, acceptedCmd *redis.MapStringStringCmd
	var trackingCmd *redis.StringCmd
	// 戻り値の err は見ない: 記録を始める前は trackingSince のキーが無く、その
	// redis.Nil が pipeline の err として返る。コマンドごとに見る。
	_, _ = s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i := range days {
			t := now.AddDate(0, 0, -i)
			days[i] = t.Format(time.DateOnly)
			dayCmds[i] = p.HGetAll(ctx, s.dayKey(t))
		}
		lastCmd = p.HGetAll(ctx, s.lastKey())
		acceptedCmd = p.HGetAll(ctx, s.acceptedKey())
		trackingCmd = p.Get(ctx, s.trackingKey())
		return nil
	})
	for _, c := range append(dayCmds, lastCmd, acceptedCmd) {
		if err := c.Err(); err != nil {
			return Report{}, fmt.Errorf("relayhealth: read: %w", err)
		}
	}
	var out Report
	if v, err := trackingCmd.Result(); err == nil {
		out.TrackingSince = parseTime(v)
	} else if err != redis.Nil {
		return Report{}, fmt.Errorf("relayhealth: read: %w", err)
	}
	// relay -> day index -> kind -> count
	perRelay := map[string][]map[string]int64{}
	for i, c := range dayCmds {
		for field, v := range c.Val() {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				continue
			}
			if field == droppedField {
				out.Dropped += n
				continue
			}
			id, kind, ok := strings.Cut(field, fieldSep)
			if !ok || id == "" || kind == "" {
				continue
			}
			if perRelay[id] == nil {
				perRelay[id] = make([]map[string]int64, Days)
			}
			if perRelay[id][i] == nil {
				perRelay[id][i] = map[string]int64{}
			}
			perRelay[id][i][kind] += n
		}
	}
	for _, r := range relays {
		st := RelayStatus{Relay: r, LastReceivedAt: parseTime(lastCmd.Val()[r.ID]), AcceptedAt: parseTime(acceptedCmd.Val()[r.ID])}
		st.Days = make([]Day, Days)
		for i := range days {
			d := Day{Date: days[i], Counts: []KindCount{}}
			if byKind := perRelay[r.ID]; byKind != nil {
				for kind, n := range byKind[i] {
					d.Counts = append(d.Counts, KindCount{Kind: kind, Count: n})
				}
				sort.Slice(d.Counts, func(a, b int) bool { return d.Counts[a].Kind < d.Counts[b].Kind })
			}
			st.Days[i] = d
		}
		st.Stale = stale(r, st.LastReceivedAt, st.AcceptedAt, out.TrackingSince, now)
		out.Relays = append(out.Relays, st)
	}
	return out, nil
}

// stale reports an accepted relay with nothing received for StaleAfter.
// 数え始めるのは、最後に受け取った時刻・承認された時刻・記録を始めた時刻の
// うち最も新しいもの。どれも無ければ (記録を始めていない) 判定しない。
func stale(r *model.Relay, last, accepted, tracking *time.Time, now time.Time) bool {
	if r == nil || r.Status != relay.StatusAccepted {
		return false
	}
	var ref time.Time
	for _, t := range []*time.Time{last, accepted, tracking} {
		if t != nil && t.After(ref) {
			ref = *t
		}
	}
	if ref.IsZero() {
		return false
	}
	return now.Sub(ref) > StaleAfter
}

func parseTime(v string) *time.Time {
	if v == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return nil
	}
	return &t
}

// SetClockForTest overrides the time source.
func (s *Store) SetClockForTest(now func() time.Time) { s.now = now }

// SetClockForTest overrides the time source.
func (s *Service) SetClockForTest(now func() time.Time) { s.now = now }

// ReportFor returns a function reading the relays from list and what each
// delivered from store (for the self-check).
func ReportFor(list func(ctx context.Context) ([]*model.Relay, error), store *Store) func(ctx context.Context) (Report, error) {
	return func(ctx context.Context) (Report, error) {
		relays, err := list(ctx)
		if err != nil {
			return Report{}, fmt.Errorf("relayhealth: list relays: %w", err)
		}
		return store.Statuses(ctx, relays)
	}
}
