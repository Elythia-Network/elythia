package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/safehttp"
)

// 外向きの要求の経路ごとの数と経路の状態を、Redis で全部のプロセスに共有する
// (#4358)。管理画面の「外向きの通信」が読む。
const (
	// outboundRouteFlushInterval is how often each process adds its route
	// counts to Redis.
	outboundRouteFlushInterval = 10 * time.Second
	// outboundRouteCountTTL is how long the counts of one day are kept after
	// the last write: the page shows the last 7 days and today.
	outboundRouteCountTTL = 9 * 24 * time.Hour
	// outboundRouteCountDays is how many days the admin page reads, today
	// included.
	outboundRouteCountDays = 8
	// outboundStatusPublishInterval is how often each process writes the state
	// of its routes.
	outboundStatusPublishInterval = 15 * time.Second
	// outboundStatusStaleAfter is how old a process's state may be before the
	// reader drops it as a process that stopped.
	outboundStatusStaleAfter = 4 * outboundStatusPublishInterval
	// outboundStatusPruneAfter is how old a process's state may be before the
	// reader removes it from the hash.
	outboundStatusPruneAfter = 10 * time.Minute
)

func outboundRouteCountKey(prefix, day string) string {
	return prefix + "outbound:count:" + day
}

func outboundStatusKey(prefix string) string { return prefix + "outbound:routes" }

// outboundRouteField is the hash field of one route count cell. "|" does not
// appear in route names (host:port), purposes or results.
func outboundRouteField(k safehttp.RouteCountKey) string {
	return k.Route + "|" + string(k.Purpose) + "|" + k.Result
}

func outboundDay(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// outboundRouteCountStore adds the route counts of this process to Redis.
type outboundRouteCountStore struct {
	rdb    *redis.Client
	prefix string
	now    func() time.Time

	warnedAt time.Time
}

// flush adds what counter counted since the last flush. When Redis cannot
// be written, the counts are kept for the next flush and a warning is logged
// at most once a minute.
//
// 書けなかった数は捨てずに次に回す。Redis の短い瞬断で、その間の数が丸ごと
// 消えないようにするため。数え直しはしないので、書けたのに応答が失われたときは
// 二重に足すことがある (数の目安としては受け入れる)。
func (s *outboundRouteCountStore) flush(ctx context.Context, counter *safehttp.RequestCounter) {
	m := counter.DrainRoutes()
	if len(m) == 0 {
		return
	}
	key := outboundRouteCountKey(s.prefix, outboundDay(s.now()))
	_, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for k, v := range m {
			p.HIncrBy(ctx, key, outboundRouteField(k), int64(v))
		}
		p.Expire(ctx, key, outboundRouteCountTTL)
		return nil
	})
	if err == nil {
		return
	}
	counter.RestoreRoutes(m)
	if now := s.now(); now.Sub(s.warnedAt) >= time.Minute {
		s.warnedAt = now
		slog.Warn("outbound: cannot store the route counts in Redis; keeping them for the next try", "error", err)
	}
}

// run flushes every interval until ctx is done, then flushes once more. It
// does nothing without Redis.
func (s *outboundRouteCountStore) run(ctx context.Context, counter *safehttp.RequestCounter, interval time.Duration) {
	if s.rdb == nil {
		<-ctx.Done()
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// 止めるときの最後の分。ctx は終わっているので、短い期限で書く。
			fctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			s.flush(fctx, counter)
			cancel()
			return
		case <-ticker.C:
			s.flush(ctx, counter)
		}
	}
}

// outboundProcessState is the JSON a process writes to the status hash.
type outboundProcessState struct {
	Role      string                `json:"role"`
	UpdatedAt time.Time             `json:"updatedAt"`
	Routes    []outboundRouteStateJ `json:"routes"`
}

type outboundRouteStateJ struct {
	Name         string     `json:"name"`
	Down         bool       `json:"down"`
	DownSince    *time.Time `json:"downSince,omitempty"`
	RetryAt      *time.Time `json:"retryAt,omitempty"`
	QuotaReached bool       `json:"quotaReached"`
	Disabled     bool       `json:"disabled"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// outboundProcessID names this process in the status hash.
func outboundProcessID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return host + "/" + strconv.Itoa(os.Getpid())
}

// outboundRouteStates returns the state of this process's routes, in the
// order of `proxies` (see safehttp.Routes.Status). It is empty when no forward proxy is configured
// (every request goes direct).
func (s *Server) outboundRouteStates() []outboundRouteStateJ {
	routes := s.outboundRoutes()
	if routes == nil {
		return []outboundRouteStateJ{}
	}
	var relay *safehttp.WorkersRelay
	if routes.HasRelay() {
		relay = s.outboundRelay()
	}
	st := routes.Status(relay)
	out := make([]outboundRouteStateJ, len(st))
	for i, r := range st {
		out[i] = outboundRouteStateJ{
			Name: r.Name, Down: r.Down, DownSince: timePtr(r.DownSince), RetryAt: timePtr(r.RetryAt),
			QuotaReached: r.QuotaReached, Disabled: r.Disabled,
		}
	}
	return out
}

// outboundStatusPublisher writes the state of this process's routes to the
// status hash.
type outboundStatusPublisher struct {
	rdb    *redis.Client
	prefix string
	id     string
	role   string
	states func() []outboundRouteStateJ
	now    func() time.Time
}

func (p *outboundStatusPublisher) publish(ctx context.Context) {
	b, err := json.Marshal(outboundProcessState{Role: p.role, UpdatedAt: p.now().UTC(), Routes: p.states()})
	if err != nil {
		return
	}
	key := outboundStatusKey(p.prefix)
	_, err = p.rdb.Pipelined(ctx, func(pl redis.Pipeliner) error {
		pl.HSet(ctx, key, p.id, b)
		// 止まったプロセスの行は読む側が捨てるが、全部のプロセスが止まったときの
		// ために、ハッシュ自体にも期限を付けておく。
		pl.Expire(ctx, key, outboundStatusStaleAfter*4)
		return nil
	})
	if err != nil {
		slog.Debug("outbound: cannot publish the route states", "error", err)
	}
}

// run publishes now and every interval until ctx is done, then removes this
// process's entry. It does nothing without Redis.
func (p *outboundStatusPublisher) run(ctx context.Context, interval time.Duration) {
	if p.rdb == nil {
		<-ctx.Done()
		return
	}
	p.publish(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = p.rdb.HDel(dctx, outboundStatusKey(p.prefix), p.id).Err()
			cancel()
			return
		case <-ticker.C:
			p.publish(ctx)
		}
	}
}

// outboundMonitor reads the shared route counts and states for the admin
// page (apiadmin.OutboundMonitor).
type outboundMonitor struct {
	rdb        *redis.Client
	prefix     string
	relay      bool
	dailyLimit int64
	// purposes と preferFor は中継を使う用途と、中継を先に使う用途 (#4413)。
	purposes  []string
	preferFor []string
	now       func() time.Time
}

// newOutboundMonitor returns the reader of admin/outbound/status for the
// config of s. s.redis.Default must be set.
func (s *Server) newOutboundMonitor() *outboundMonitor {
	return &outboundMonitor{
		rdb:        s.redis.Default,
		prefix:     s.config.Redis.KeyPrefix(),
		relay:      s.outboundRelay() != nil,
		dailyLimit: s.config.WorkersRelay.DailyLimit,
		purposes:   s.config.WorkersRelay.Purposes,
		preferFor:  s.config.WorkersRelay.PreferFor,
		now:        time.Now,
	}
}

// OutboundStatus implements apiadmin.OutboundMonitor.
func (m *outboundMonitor) OutboundStatus(ctx context.Context) (apiadmin.OutboundStatus, error) {
	now := m.now()
	out := apiadmin.OutboundStatus{
		Relay:     apiadmin.OutboundRelayStatus{Configured: m.relay, DailyLimit: m.dailyLimit},
		Processes: []apiadmin.OutboundProcessStatus{},
		Days:      make([]apiadmin.OutboundDayCounts, 0, outboundRouteCountDays),
	}
	if m.relay {
		out.Relay.Purposes = slices.Clone(m.purposes)
		out.Relay.PreferFor = slices.Clone(m.preferFor)
	}
	days := make([]string, outboundRouteCountDays)
	countCmds := make([]*redis.MapStringStringCmd, outboundRouteCountDays)
	var relayCmd *redis.StringCmd
	var statusCmd *redis.MapStringStringCmd
	// UTC にしてから日を引く。ローカル時刻のまま引くと、夏時間のある TZ では
	// UTC の 0 時の前後で日が飛ぶか重なる。
	nowUTC := now.UTC()
	// 戻り値の err は見ない: 中継の当日の件数のキーは、UTC の 0 時から最初の中継
	// の要求まで無く、そのときの redis.Nil が pipeline の err として返り、ほかの
	// コマンドの本当のエラーを隠す。コマンドごとに見る。
	_, _ = m.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i := range days {
			days[i] = outboundDay(nowUTC.AddDate(0, 0, -i))
			countCmds[i] = p.HGetAll(ctx, outboundRouteCountKey(m.prefix, days[i]))
		}
		if m.relay {
			relayCmd = p.Get(ctx, (&redisRelayCounter{prefix: m.prefix}).key(days[0]))
		}
		statusCmd = p.HGetAll(ctx, outboundStatusKey(m.prefix))
		return nil
	})
	for _, c := range countCmds {
		if err := c.Err(); err != nil {
			return apiadmin.OutboundStatus{}, fmt.Errorf("outbound status: counts: %w", err)
		}
	}
	if err := statusCmd.Err(); err != nil {
		return apiadmin.OutboundStatus{}, fmt.Errorf("outbound status: route states: %w", err)
	}
	if relayCmd != nil {
		if err := relayCmd.Err(); err != nil && err != redis.Nil {
			return apiadmin.OutboundStatus{}, fmt.Errorf("outbound status: relay count: %w", err)
		}
	}
	for i, day := range days {
		d := apiadmin.OutboundDayCounts{Date: day, Counts: []apiadmin.OutboundCount{}}
		for field, v := range countCmds[i].Val() {
			parts := strings.SplitN(field, "|", 3)
			n, perr := strconv.ParseInt(v, 10, 64)
			if len(parts) != 3 || perr != nil {
				continue
			}
			d.Counts = append(d.Counts, apiadmin.OutboundCount{Route: parts[0], Purpose: parts[1], Result: parts[2], Count: n})
		}
		sort.Slice(d.Counts, func(a, b int) bool {
			x, y := d.Counts[a], d.Counts[b]
			if x.Route != y.Route {
				return x.Route < y.Route
			}
			if x.Purpose != y.Purpose {
				return x.Purpose < y.Purpose
			}
			return x.Result < y.Result
		})
		out.Days = append(out.Days, d)
	}
	if relayCmd != nil {
		if n, perr := strconv.ParseInt(relayCmd.Val(), 10, 64); perr == nil {
			out.Relay.TodayCount = n
		}
	}
	var gone []string
	for id, raw := range statusCmd.Val() {
		var st outboundProcessState
		if json.Unmarshal([]byte(raw), &st) != nil {
			gone = append(gone, id)
			continue
		}
		if age := now.Sub(st.UpdatedAt); age > outboundStatusStaleAfter {
			// 異常終了したプロセスは自分の行を消せず、ほかのプロセスが期限を延ばし
			// 続けるので、十分に古い行はここで消す。時計のずれで生きているプロセスの
			// 行を消さないよう、出さない基準 (1 分) より長く取る。消しても、生きて
			// いれば 15 秒後にまた書く。
			if age > outboundStatusPruneAfter {
				gone = append(gone, id)
			}
			continue
		}
		ps := apiadmin.OutboundProcessStatus{ID: id, Role: st.Role, UpdatedAt: st.UpdatedAt, Routes: make([]apiadmin.OutboundRouteStatus, len(st.Routes))}
		for i, r := range st.Routes {
			ps.Routes[i] = apiadmin.OutboundRouteStatus{
				Name: r.Name, Down: r.Down, DownSince: r.DownSince, RetryAt: r.RetryAt,
				QuotaReached: r.QuotaReached, Disabled: r.Disabled,
			}
		}
		out.Processes = append(out.Processes, ps)
	}
	sort.Slice(out.Processes, func(a, b int) bool { return out.Processes[a].ID < out.Processes[b].ID })
	if len(gone) > 0 {
		_ = m.rdb.HDel(ctx, outboundStatusKey(m.prefix), gone...).Err()
	}
	return out, nil
}

// relayDisabledRefresh is how often workersRelayDisabled reads the meta
// again.
const relayDisabledRefresh = 5 * time.Second

// relayDisabledFlag is the copy of meta.workersRelayDisabled the relay Worker
// reads for every request (#4358).
//
// 要求ごとにキャッシュ付きの meta を読むと、キャッシュが切れたとき (5 分ごとと、
// meta を更新するたび) に、排他ロックを持ったまま DB を引く間、中継の対象の
// 配送がすべて待つ。DB が落ちていると失敗はキャッシュされないので、要求ごとに
// 問い合わせが並ぶ。写しを持ち、古くなったら裏で 1 本だけ読み直す。
type relayDisabledFlag struct {
	value atomic.Bool
	// loadedAt は relayDisabledEpoch からの経過 (単調時計) に 1 を足したもの。0 は未読。
	// 壁時計の時刻で持つと、NTP で時計が戻った分だけ読み直しが止まる。
	loadedAt   atomic.Int64
	refreshing atomic.Bool
}

// relayDisabledEpoch is the monotonic origin of relayDisabledFlag.loadedAt.
var relayDisabledEpoch = time.Now()

func relayDisabledNow() int64 { return int64(time.Since(relayDisabledEpoch)) + 1 }

// workersRelayDisabled reports whether an administrator turned the relay
// Worker off (meta.workersRelayDisabled, #4358). The first call reads the
// cached meta; later calls return the copy and, when it is older than
// relayDisabledRefresh, read the meta again in the background. When the meta
// cannot be read the last value stays (false before the first read), so the
// relay stays in use.
func (s *Server) workersRelayDisabled() bool {
	if s.outboundMeta == nil {
		return false
	}
	f := &s.outboundRelayDisabled
	at := f.loadedAt.Load()
	if at == 0 {
		// 最初の 1 回は待って読む。起動の直後に、止めたはずの中継を使わないため。
		s.refreshRelayDisabled()
		return f.value.Load()
	}
	if time.Duration(relayDisabledNow()-at) >= relayDisabledRefresh && f.refreshing.CompareAndSwap(false, true) {
		go func() {
			defer f.refreshing.Store(false)
			s.refreshRelayDisabled()
		}()
	}
	return f.value.Load()
}

func (s *Server) refreshRelayDisabled() {
	if s.outboundMeta == nil {
		return
	}
	if m, err := s.outboundMeta.Fetch(); err == nil && m != nil {
		s.outboundRelayDisabled.value.Store(m.WorkersRelayDisabled)
	}
	s.outboundRelayDisabled.loadedAt.Store(relayDisabledNow())
}
