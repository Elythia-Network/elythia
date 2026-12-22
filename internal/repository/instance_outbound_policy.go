package repository

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/elythia-network/elythia/internal/model"
)

// 連合先のサーバーごとの、外向きの接続の経路と address family (#4510、親 #3482)。
//
// 外向きの接続のたびに引かれるので、設定のある行 (どちらかが default でない) だけを
// 全件メモリに持つ。読み手はロックを取らず、DB も待たない。古くなったら裏で読み直す。

// Values of instance."outboundRoute".
const (
	OutboundRouteDefault = "default"
	OutboundRouteDirect  = "direct"
	OutboundRouteProxy   = "proxy"
	OutboundRouteRelay   = "relay"
)

// Values of instance."outboundAddressFamily".
const (
	OutboundFamilyDefault    = "default"
	OutboundFamilyIPv4       = "ipv4"
	OutboundFamilyIPv6       = "ipv6"
	OutboundFamilyPreferIPv4 = "prefer-ipv4"
	OutboundFamilyPreferIPv6 = "prefer-ipv6"
)

// ValidOutboundRoute reports whether s is a value of instance."outboundRoute".
func ValidOutboundRoute(s string) bool {
	switch s {
	case OutboundRouteDefault, OutboundRouteDirect, OutboundRouteProxy, OutboundRouteRelay:
		return true
	}
	return false
}

// ValidOutboundFamily reports whether s is a value of
// instance."outboundAddressFamily".
func ValidOutboundFamily(s string) bool {
	switch s {
	case OutboundFamilyDefault, OutboundFamilyIPv4, OutboundFamilyIPv6, OutboundFamilyPreferIPv4, OutboundFamilyPreferIPv6:
		return true
	}
	return false
}

// InstanceOutboundPolicy is the outbound route and address family of one
// remote server.
type InstanceOutboundPolicy struct {
	Route  string
	Family string
}

// ErrInvalidOutboundPolicy is returned for a route or family that is not one
// of the values of the columns.
var ErrInvalidOutboundPolicy = errors.New("repository: invalid outbound route or address family")

// defaultOutboundPolicyTTL is how long a loaded snapshot is used before it is
// loaded again in the background: the backstop for a missed invalidation.
const defaultOutboundPolicyTTL = time.Minute

// outboundPolicyRetry is how long a failed load waits before the next try.
//
// 読めない間 (DB の停止など) は前の値で答え、外向きの要求のたびには読みに
// 行かない。要求のたびに試すと、配送の数だけ接続の試行と Warn が出る。
const outboundPolicyRetry = 10 * time.Second

// outboundPolicySnapshot is one load of the policies.
type outboundPolicySnapshot struct {
	byHost map[string]InstanceOutboundPolicy
	at     time.Time
}

// CachedInstanceOutboundPolicies holds the outbound policies of the remote
// servers that have one, read from the instance table (#4510).
type CachedInstanceOutboundPolicies struct {
	db     *gorm.DB
	ttl    time.Duration
	now    func() time.Time
	logger *slog.Logger
	// loadFn は読み込み。テストが DB の失敗を入れるために差し替える。
	loadFn func() (map[string]InstanceOutboundPolicy, error)

	snap atomic.Pointer[outboundPolicySnapshot]
	// loading は裏の読み直しが走っている間 true。同時に 1 つだけ走らせる。
	loading atomic.Bool
	// again は、読み直しの最中に来た読み直しの求め。読み込みが知らせより前の
	// 値を読んだかもしれないので、終わった後にもう 1 回読む。
	again atomic.Bool
	// loadMu は Refresh の読み込みを順に並べる (遅れて終わった古い読み込みが、
	// 新しい読み込みの結果を上書きしないように)。
	loadMu sync.Mutex
	// wg は裏の読み直しを数える (テストで終わりを待つ)。
	wg sync.WaitGroup

	// onChange は SetOutboundPolicy / SetOutboundPolicyIf の成功後に呼ばれる。他のプロセスへ知らせる。
	onChange func()
}

// NewCachedInstanceOutboundPolicies returns the cache of the policies in db.
// Nothing is read until the first lookup or Refresh.
func NewCachedInstanceOutboundPolicies(db *gorm.DB) *CachedInstanceOutboundPolicies {
	c := &CachedInstanceOutboundPolicies{db: db, ttl: defaultOutboundPolicyTTL, now: time.Now, logger: slog.Default()}
	c.loadFn = c.load
	return c
}

// SetInvalidationHook registers a callback fired after a successful
// SetOutboundPolicy or SetOutboundPolicyIf, in addition to the local reload.
func (c *CachedInstanceOutboundPolicies) SetInvalidationHook(fn func()) {
	c.onChange = fn
}

// Lookup returns the policy of host (punycode; case, a port, brackets and a
// trailing dot are ignored) and whether it has one. It never blocks: before the first load, and while a
// stale snapshot is reloaded in the background, it answers from what it has.
func (c *CachedInstanceOutboundPolicies) Lookup(host string) (InstanceOutboundPolicy, bool) {
	s := c.snap.Load()
	if s == nil || c.now().Sub(s.at) >= c.ttl {
		// 古くなったための読み直しは、走っている読み込みがあればそれで足りる。
		c.reloadInBackground(false)
	}
	if s == nil {
		return InstanceOutboundPolicy{}, false
	}
	p, ok := s.byHost[outboundPolicyKey(host)]
	return p, ok
}

// Refresh loads the policies now. On failure the previous policies are kept,
// and lookups do not try again for outboundPolicyRetry.
func (c *CachedInstanceOutboundPolicies) Refresh() error {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	at := c.now()
	m, err := c.loadFn()
	if err != nil {
		var prev map[string]InstanceOutboundPolicy
		if s := c.snap.Load(); s != nil {
			prev = s.byHost
		}
		// 前の値のまま、次に試すのを失敗から outboundPolicyRetry の後にする。
		// 読み込みの前の時刻から数えると、接続の待ちが長いときに保存した時点で
		// もう古く、続けて試すことになる。
		c.snap.Store(&outboundPolicySnapshot{byHost: prev, at: c.now().Add(outboundPolicyRetry - c.ttl)})
		return err
	}
	c.snap.Store(&outboundPolicySnapshot{byHost: m, at: at})
	return nil
}

// Invalidate reloads the policies in the background. Exported so that a
// cross-process subscriber can make this process read the new values.
//
// 捨てずに読み直す。捨てると、読み直すまでの間すべての連合先が既定の経路に
// 戻る (direct のはずのホストが proxy を通るなど)。
func (c *CachedInstanceOutboundPolicies) Invalidate() {
	c.reloadInBackground(true)
}

// DropLocal reads the policies again now, without notifying other processes
// (#3721). If they cannot be read, the previous ones are kept.
//
// 捨てずに読み直す (reloadOnDrop と同じ考え、#3777)。捨てると、読み直すまでの
// 間すべての連合先が既定の経路に戻る。読み込みは loadMu で順に並ぶので、
// 走っていた古い読み込みの結果が後から上書きすることも無い。
func (c *CachedInstanceOutboundPolicies) DropLocal() {
	if err := c.Refresh(); err != nil {
		c.logger.Warn("instance outbound policy: reload on drop failed; keeping the previous policies", slog.Any("error", err))
	}
}

// SetOutboundPolicy stores the policy of the instance of host, and reloads
// the policies of this process before it returns. It reports whether the
// instance exists.
func (c *CachedInstanceOutboundPolicies) SetOutboundPolicy(host string, p InstanceOutboundPolicy) (bool, error) {
	return c.setOutboundPolicy(host, nil, p)
}

// SetOutboundPolicyIf stores p like SetOutboundPolicy, but only while the
// stored policy of the instance is still expected. It reports false when the
// instance is gone or its policy has changed since the caller read it (#4511).
//
// 管理画面で別々の項目を同時に変えたとき、後から書いた側が、読んだ古い値で
// もう片方を上書きしないようにする。
func (c *CachedInstanceOutboundPolicies) SetOutboundPolicyIf(host string, expected, p InstanceOutboundPolicy) (bool, error) {
	return c.setOutboundPolicy(host, &expected, p)
}

func (c *CachedInstanceOutboundPolicies) setOutboundPolicy(host string, expected *InstanceOutboundPolicy, p InstanceOutboundPolicy) (bool, error) {
	if !ValidOutboundRoute(p.Route) || !ValidOutboundFamily(p.Family) {
		return false, ErrInvalidOutboundPolicy
	}
	q := c.db.Model(&model.Instance{}).Where("host = ?", host)
	if expected != nil {
		q = q.Where(`"outboundRoute" = ? AND "outboundAddressFamily" = ?`, expected.Route, expected.Family)
	}
	res := q.Updates(map[string]any{"outboundRoute": p.Route, "outboundAddressFamily": p.Family})
	if res.Error != nil {
		return false, fmt.Errorf("set outbound policy of %s: %w", host, res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	// このプロセスは、返る前に新しい値で動くようにする。読めなくても書き込みは
	// 済んでいるので、失敗にはせず裏の読み直しに任せる。
	if err := c.Refresh(); err != nil {
		c.logger.Warn("instance outbound policy: reload after a change failed", slog.Any("error", err))
		c.reloadInBackground(true)
	}
	if c.onChange != nil {
		c.onChange()
	}
	return true, nil
}

// wait blocks until the background reloads started so far have finished.
// Test-only.
func (c *CachedInstanceOutboundPolicies) wait() { c.wg.Wait() }

// reloadInBackground starts a load unless one is running. With again, a load
// that is running is followed by one more: it may have read the rows before
// the change that asked for this one.
func (c *CachedInstanceOutboundPolicies) reloadInBackground(again bool) {
	if again {
		c.again.Store(true)
	}
	if !c.loading.CompareAndSwap(false, true) {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		for {
			c.again.Store(false)
			if err := c.Refresh(); err != nil {
				// 読めなければ前の値のまま動き、outboundPolicyRetry の後に試す。
				// 失敗の後は続けて読まない (読めない間に来た求めで、待たずに試すことになる)。
				c.logger.Warn("instance outbound policy: reload failed", slog.Any("error", err))
				c.again.Store(false)
			}
			c.loading.Store(false)
			// 読んでいる間に来た求めは、CAS に負けて捨てられているので、もう 1 回読む。
			if !c.again.Load() || !c.loading.CompareAndSwap(false, true) {
				return
			}
		}
	}()
}

type outboundPolicyRow struct {
	Host                  string
	OutboundRoute         string `gorm:"column:outboundRoute"`
	OutboundAddressFamily string `gorm:"column:outboundAddressFamily"`
}

func (c *CachedInstanceOutboundPolicies) load() (map[string]InstanceOutboundPolicy, error) {
	var rows []outboundPolicyRow
	err := c.db.Model(&model.Instance{}).
		Select(`host, "outboundRoute", "outboundAddressFamily"`).
		Where(`"outboundRoute" <> ? OR "outboundAddressFamily" <> ?`, OutboundRouteDefault, OutboundFamilyDefault).
		Order("host").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("load instance outbound policies: %w", err)
	}
	m := make(map[string]InstanceOutboundPolicy, len(rows))
	from := make(map[string]string, len(rows))
	for _, r := range rows {
		k := outboundPolicyKey(r.Host)
		// port だけが違う行が複数あれば、port の無い行を、無ければ host の小さい
		// 行を使う (DB の並びの順に頼らない)。
		if prev, ok := from[k]; ok && !preferPolicyRow(r.Host, prev) {
			continue
		}
		from[k] = r.Host
		m[k] = InstanceOutboundPolicy{Route: r.OutboundRoute, Family: r.OutboundAddressFamily}
	}
	return m, nil
}

// outboundPolicyKey returns the name a lookup uses for the instance host h:
// lowercase, without a port.
//
// instance.host は port を含みうる (`host:port`)。接続の層が持つのは名前だけ
// (port は宛先の port で、instance の port とは別物) なので、port を外して引く。
func outboundPolicyKey(h string) string {
	h = strings.ToLower(h)
	if name, _, err := net.SplitHostPort(h); err == nil {
		h = name
	}
	h = strings.TrimSuffix(strings.Trim(h, "[]"), ".")
	return h
}

// preferPolicyRow reports whether the row of host a wins over the row of host
// b of the same key: the one without a port, else the smaller host.
func preferPolicyRow(a, b string) bool {
	_, _, aErr := net.SplitHostPort(a)
	_, _, bErr := net.SplitHostPort(b)
	if aBare, bBare := aErr != nil, bErr != nil; aBare != bBare {
		return aBare
	}
	return a < b
}
