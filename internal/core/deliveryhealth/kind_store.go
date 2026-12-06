package deliveryhealth

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Per-kind delivery counts (#3060).
//
// 分ごとのバケット (最大 1 時間) では、1 日に数十件しかない配送の失敗がほとんど
// 見えない。種別ごとの数は UTC の日ごとのハッシュに足し、当日と過去 7 日を読む。
// 失敗はホスト x 種別 x 分類、全体は種別 x 分類で持つ (成功までホストごとに
// 持つと、配送先の数だけ行が増える)。
const (
	// KindDays is how many UTC days QueryKinds reads, today included.
	KindDays = 8
	// kindTTL keeps a day's hash for a day longer than the oldest day read.
	kindTTL = (KindDays + 1) * 24 * time.Hour
	// maxKindFieldsPerDay bounds the fields of a day's hash. 1 回の書き込みの
	// 上限 (maxKindCells) だけでは、落ちた相手が試すたびに別の行を作り、1 日の
	// ハッシュが伸び続ける (ブレーカーの試行も 7 日の自動停止まで続く)。超えたら
	// 相手ごとの行を書かずに dropped へ回す (全体の行は書く)。
	maxKindFieldsPerDay = 20000
	// MaxFailuresPerDay bounds the failure rows QueryKinds returns per day (the
	// most first). 応答と画面の合算を、行の数によらず小さく保つ。
	MaxFailuresPerDay = 500
)

// KindCount is one cell of the per-kind counts of a day. Host is empty in the
// totals.
type KindCount struct {
	Host  string       `json:"host,omitempty"`
	Kind  string       `json:"kind"`
	Class OutcomeClass `json:"class"`
	Count int64        `json:"count"`
}

// KindDay is the per-kind counts of one UTC day.
type KindDay struct {
	// Date is the UTC day (YYYY-MM-DD).
	Date string
	// Totals are the counts of every host by kind and class.
	Totals []KindCount
	// Failures are the failed deliveries by host, kind and class.
	Failures []KindCount
	// Dropped is how many failures of the day were left out of Failures for
	// exceeding the per-flush or per-day caps. Totals still count them.
	Dropped int64
	// OmittedFailures is how many failure rows past MaxFailuresPerDay were not
	// returned.
	OmittedFailures int
}

// kindDroppedField holds the dropped counts of a day. "|" を含まないので、
// セルの行 (host|kind|class) と取り違えない。
const kindDroppedField = "dropped"

// kindKey returns the hash of the per-kind counts of the UTC day of t.
func (s *Store) kindKey(t time.Time) string {
	return s.prefix + ":kind:" + t.UTC().Format(time.DateOnly)
}

// kindField is the hash field of a cell. host は DNS 名、kind は英数字と "/"
// (activitypub.ActivityKind) なので、どちらも "|" を含まない。全体は host を
// 空にする。
func kindField(k KindKey) string {
	return k.Host + fieldSep + k.Kind + fieldSep + string(k.Class)
}

// FlushKinds adds per-kind counts, and the counts dropped for exceeding the
// in-memory cap, to today's hash.
func (s *Store) FlushKinds(ctx context.Context, m map[KindKey]int64, dropped int64) error {
	if s.rdb == nil || (len(m) == 0 && dropped == 0) {
		return nil
	}
	key := s.kindKey(s.clock())
	// 1 日の行が上限に達していたら、相手ごとの行は書かずに dropped へ回す。
	// 読めないときは書く側に倒す (観測のために書き込みを止めない)。
	full := false
	if n, err := s.rdb.HLen(ctx, key).Result(); err == nil && n >= maxKindFieldsPerDay {
		full = true
	}
	pipe := s.rdb.Pipeline()
	for k, n := range m {
		if n == 0 {
			continue
		}
		if full && k.Host != "" {
			dropped += n
			continue
		}
		pipe.HIncrBy(ctx, key, kindField(k), n)
	}
	if dropped > 0 {
		pipe.HIncrBy(ctx, key, kindDroppedField, dropped)
	}
	pipe.Expire(ctx, key, kindTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("deliveryhealth: flush kinds: %w", err)
	}
	return nil
}

// QueryKinds reads the per-kind counts of today and the previous days, today
// first.
func (s *Store) QueryKinds(ctx context.Context) ([]KindDay, error) {
	if s.rdb == nil {
		return nil, nil
	}
	// UTC にしてから日を引く (ローカル時刻のままだと夏時間で日が飛ぶ)。
	now := s.clock().UTC()
	days := make([]time.Time, KindDays)
	cmds := make([]*redis.MapStringStringCmd, KindDays)
	pipe := s.rdb.Pipeline()
	for i := range days {
		days[i] = now.AddDate(0, 0, -i)
		cmds[i] = pipe.HGetAll(ctx, s.kindKey(days[i]))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("deliveryhealth: query kinds: %w", err)
	}
	out := make([]KindDay, 0, KindDays)
	for i, day := range days {
		d := KindDay{Date: day.Format(time.DateOnly), Totals: []KindCount{}, Failures: []KindCount{}}
		for field, v := range cmds[i].Val() {
			n, err := strconv.ParseInt(v, 10, 64)
			if field == kindDroppedField {
				if err == nil {
					d.Dropped = n
				}
				continue
			}
			parts := strings.SplitN(field, fieldSep, 3)
			if len(parts) != 3 || err != nil || parts[1] == "" {
				continue
			}
			c := KindCount{Host: parts[0], Kind: parts[1], Class: OutcomeClass(parts[2]), Count: n}
			if c.Host == "" {
				d.Totals = append(d.Totals, c)
			} else {
				d.Failures = append(d.Failures, c)
			}
		}
		sort.Slice(d.Totals, func(a, b int) bool {
			x, y := d.Totals[a], d.Totals[b]
			if x.Kind != y.Kind {
				return x.Kind < y.Kind
			}
			return x.Class < y.Class
		})
		// 失敗は多い順に並べる (画面は上から見る)。同数は host・種別・分類の順。
		sort.Slice(d.Failures, func(a, b int) bool {
			x, y := d.Failures[a], d.Failures[b]
			if x.Count != y.Count {
				return x.Count > y.Count
			}
			if x.Host != y.Host {
				return x.Host < y.Host
			}
			if x.Kind != y.Kind {
				return x.Kind < y.Kind
			}
			return x.Class < y.Class
		})
		if len(d.Failures) > MaxFailuresPerDay {
			d.OmittedFailures = len(d.Failures) - MaxFailuresPerDay
			d.Failures = d.Failures[:MaxFailuresPerDay]
		}
		out = append(out, d)
	}
	return out, nil
}
