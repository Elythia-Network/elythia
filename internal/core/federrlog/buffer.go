package federrlog

import (
	"context"
	"log/slog"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/elythia-network/elythia/internal/misc/colfit"
	"github.com/elythia-network/elythia/internal/model"
)

// Target is where Buffer writes the coalesced failures
// (repository.FederationErrorRepository).
type Target interface {
	InsertFederationErrors(rows []model.FederationError) error
}

// IDGenerator generates the row ids (misc/id.Generator).
type IDGenerator interface {
	Generate(t time.Time) string
}

// Limits on the distinct failures one flush window holds (#4419). Failures
// of new keys beyond them are dropped (and counted in the log) until the next
// flush.
//
// 枠は 3 つに分ける。受信は相手が送る量で決まり、送信と鍵の取得はこちらの動きで
// 決まるので、受信で埋められても送信・鍵の取得の記録を落とさないため。
//
//   - MaxPendingOutgoing は送信と鍵の取得の枠。送信の失敗は (ホスト, こちらの利用者,
//     理由) ごとに 1 行なので、大きなサーバーが落ちた 1 分でも、投稿した利用者の数で
//     収まる値にした
//   - MaxPendingInboundVerified は署名を確かめた受信の枠。自分のドメインと鍵を持つ
//     相手なら確かめた受信を好きなだけ送れるので、送信と分けた。下の
//     MaxInboundActorsPerHost で 1 つのホストが持てる行は (理由ごとに) 21 までなので、
//     200 は 10 前後のホストが同時に失敗しても足りる
//   - MaxPendingInboundUnverified は署名を確かめていない受信の枠。inbox へ無認証で誰でも
//     送れる。埋め続けられても 1 プロセスで 1 分に 100 行、7 日で約 100 万行
//     (1 行おおむね 0.5KB で 500MB 程度) に収まり、攻撃をやめれば 7 日で消える
//   - MaxInboundActorsPerHost は、受信の失敗で、同じ (ホスト, 理由, 確かめたか) に
//     actor とこちらの利用者の組を分けて持つ数。超えた分は actor と利用者を持たない
//     (ホスト, 理由) の 1 行にまとめる。1 つのサーバーの設定の誤り (時計のずれなど) で
//     失敗する顔ぶれを見るには 20 で足り、actor や宛先を変えて枠を埋める形はホストごとに
//     21 行で止まる
const (
	MaxPendingOutgoing          = 500
	MaxPendingInboundVerified   = 200
	MaxPendingInboundUnverified = 100
	MaxInboundActorsPerHost     = 20
)

// maxConsecutiveRowFailures is how many single-row writes in a row may fail
// before the fallback after a failed batch gives up.
//
// まとめた書き込みが DB の障害で落ちたときに、1 行ずつの書き直しが窓の行の数だけ
// 失敗し続けて Close を遅らせないため。1 行だけ壊れているなら、続けて落ちることは無い。
const maxConsecutiveRowFailures = 3

// Column limits of federation_error (migration/000198_federation_error.up.sql).
const (
	maxHostRunes         = 128
	maxURIRunes          = 512
	maxLocalUserIDRunes  = 32
	maxActivityTypeRunes = 64
	maxMessageRunes      = 256
)

type bufferKey struct {
	direction   string
	host        string
	actorURI    string
	localUserID string
	reason      string
	verified    bool
}

type hostReason struct {
	host     string
	reason   string
	verified bool
}

// budget is which limit a key counts against.
type budget int

const (
	budgetOutgoing budget = iota
	budgetInboundVerified
	budgetInboundUnverified
	budgetCount
)

var budgetLimits = [budgetCount]int{MaxPendingOutgoing, MaxPendingInboundVerified, MaxPendingInboundUnverified}

func budgetOf(k bufferKey) budget {
	switch {
	case k.direction != DirectionInbound:
		return budgetOutgoing
	case k.verified:
		return budgetInboundVerified
	}
	return budgetInboundUnverified
}

// Buffer coalesces failures with the same (direction, host, actor, local
// user, reason, verified) within one flush window into one row with a count, and
// writes the rows every flush interval (#4419).
//
// 記録は受信・送信の処理の中で呼ばれるので、DB には書かず、メモリに積むだけにする。
// 書き込みの失敗はログに出して捨てる(積み直すとメモリが膨らむ)。窓の中の記録は
// プロセスが落ちると失われる。閉じた後の記録は捨てる(書き通すと、閉じた後の
// 受信・送信が DB の書き込みを待つため)。
type Buffer struct {
	target  Target
	idGen   IDGenerator
	clock   func() time.Time
	flushIn time.Duration

	mu      sync.Mutex
	pending map[bufferKey]*model.FederationError
	// keys は pending の鍵を枠ごとに数えたもの。
	keys [budgetCount]int
	// inboundActors は、受信の失敗で actor か利用者を持つ鍵の、(ホスト, 理由,
	// 確かめたか) ごとの数。
	inboundActors map[hostReason]int
	dropped       int
	closed        bool

	stopCh    chan struct{}
	doneCh    chan struct{}
	started   atomic.Bool
	closeOnce sync.Once
}

// NewBuffer returns a Buffer that writes to target every flushInterval.
// flushInterval <= 0 means one minute.
func NewBuffer(target Target, idGen IDGenerator, flushInterval time.Duration) *Buffer {
	if flushInterval <= 0 {
		flushInterval = time.Minute
	}
	return &Buffer{
		target:        target,
		idGen:         idGen,
		clock:         time.Now,
		flushIn:       flushInterval,
		pending:       make(map[bufferKey]*model.FederationError),
		inboundActors: make(map[hostReason]int),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
}

// Record adds one failure. Entries without a direction, host or reason are
// ignored, and so are unverified entries whose host is an IP address. It
// never blocks on the database.
func (b *Buffer) Record(e Entry) {
	if b == nil {
		return
	}
	host := normalizeHost(e.Host)
	if e.Direction == "" || e.Reason == "" || host == "" {
		return
	}
	// ホストは切ると別のホストになるので、列に入らなければ記録しない。URI も切らずに
	// 値ごと捨てる (colfit の規則)。列に入らない値の行を積むと、その窓の書き込みごと
	// 落ちるので、先に弾く。
	if !colfit.Storable(host) || !colfit.Fits(host, maxHostRunes) ||
		!colfit.Storable(e.Direction) || !colfit.Storable(e.Reason) {
		return
	}
	// 確かめていないホストが IP のものは残さない (IP を残さない決まり)。確かめた相手の
	// ホストが IP のときは、その IP がサーバーの名前そのもの (user.host と同じ値) なので残す。
	if !e.Verified && isIPHost(host) {
		return
	}
	k := bufferKey{
		direction:   e.Direction,
		host:        host,
		actorURI:    fitOrEmpty(e.ActorURI, maxURIRunes),
		localUserID: fitOrEmpty(e.LocalUserID, maxLocalUserIDRunes),
		reason:      e.Reason,
		verified:    e.Verified,
	}
	now := b.clock()

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	row, ok := b.pending[k]
	hr := hostReason{k.host, k.reason, k.verified}
	if !ok && k.direction == DirectionInbound && (k.actorURI != "" || k.localUserID != "") &&
		b.inboundActors[hr] >= MaxInboundActorsPerHost {
		// 同じホストで actor や宛先を変えて送られる分は、ホストだけの行にまとめる。
		k.actorURI, k.localUserID = "", ""
		row, ok = b.pending[k]
	}
	if !ok {
		bud := budgetOf(k)
		if b.keys[bud] >= budgetLimits[bud] {
			b.dropped++
			return
		}
		row = &model.FederationError{
			CreatedAt:   now,
			Direction:   k.direction,
			Host:        k.host,
			ActorURI:    optional(k.actorURI),
			LocalUserID: optional(k.localUserID),
			Reason:      k.reason,
			Verified:    k.verified,
		}
		b.pending[k] = row
		b.keys[bud]++
		if k.direction == DirectionInbound && (k.actorURI != "" || k.localUserID != "") {
			b.inboundActors[hr]++
		}
	}
	row.Count++
	row.LastSeenAt = now
	// activity と status と文は、窓の中で最後に起きたものを残す (今の状態に近いため)。
	if v := fitOrEmpty(e.ActivityType, maxActivityTypeRunes); v != "" {
		row.ActivityType = &v
	}
	if v := fitOrEmpty(e.ActivityID, maxURIRunes); v != "" {
		row.ActivityID = &v
	}
	if e.HTTPStatus > 0 {
		s := e.HTTPStatus
		row.HTTPStatus = &s
	}
	if e.Err != nil {
		row.Message = Message(e.Err)
	}
}

// Message returns the short message stored for err: IP addresses removed,
// made storable and cut to the column.
func Message(err error) string {
	if err == nil {
		return ""
	}
	return colfit.TruncateRunes(colfit.ToStorable(stripControl(ScrubIPs(err.Error()))), maxMessageRunes)
}

// stripControl replaces control characters with spaces. 文には相手の応答の
// status の文言 (resp.Status) などが入るので、改行や端末の制御文字を持ち込ませない。
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// normalizeHost lower-cases host and drops a trailing dot, the form
// instance.host and the admin API's host filter use.
func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// isIPHost reports whether host (possibly with a port) is an IP address.
func isIPHost(host string) bool {
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return true
	}
	_, err := netip.ParseAddrPort(host)
	return err == nil
}

func fitOrEmpty(s string, max int) string {
	if s == "" || !colfit.Storable(s) || !colfit.Fits(s, max) {
		return ""
	}
	return s
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Start spawns the background flush goroutine. Calling it again is a no-op.
func (b *Buffer) Start(ctx context.Context) {
	if !b.started.CompareAndSwap(false, true) {
		return
	}
	go b.runLoop(ctx)
}

// Close stops recording, writes the pending rows and stops the background
// goroutine. Without a prior Start it flushes synchronously.
func (b *Buffer) Close() {
	b.markClosed()
	if !b.started.Load() {
		b.FlushNow()
		return
	}
	// 同時に 2 回呼ばれても stopCh を 2 回閉じない。
	b.closeOnce.Do(func() { close(b.stopCh) })
	<-b.doneCh
}

func (b *Buffer) markClosed() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
}

func (b *Buffer) runLoop(ctx context.Context) {
	defer close(b.doneCh)
	ticker := time.NewTicker(b.flushIn)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			b.markClosed()
			b.FlushNow()
			return
		case <-b.stopCh:
			b.FlushNow()
			return
		case <-ticker.C:
			b.FlushNow()
		}
	}
}

// FlushNow writes the pending rows synchronously.
func (b *Buffer) FlushNow() {
	b.mu.Lock()
	pending, dropped := b.pending, b.dropped
	b.pending = make(map[bufferKey]*model.FederationError, len(pending))
	b.inboundActors = make(map[hostReason]int)
	b.keys, b.dropped = [budgetCount]int{}, 0
	b.mu.Unlock()

	if dropped > 0 {
		slog.Warn("federation error log: dropped failures over the per-window limits",
			"dropped", dropped, "outgoingLimit", MaxPendingOutgoing,
			"inboundVerifiedLimit", MaxPendingInboundVerified, "inboundUnverifiedLimit", MaxPendingInboundUnverified)
	}
	if len(pending) == 0 {
		return
	}
	rows := make([]model.FederationError, 0, len(pending))
	for _, r := range pending {
		r.ID = b.idGen.Generate(r.CreatedAt)
		rows = append(rows, *r)
	}
	if err := b.target.InsertFederationErrors(rows); err != nil {
		// まとめた書き込みは 1 行の誤りで全部落ちる。1 行ずつ書き直して、書ける行は残す。
		// DB が落ちているときは続けて失敗するので、maxConsecutiveRowFailures で諦める。
		failed, streak := 0, 0
		for i := range rows {
			if streak >= maxConsecutiveRowFailures {
				failed += len(rows) - i
				break
			}
			if err := b.target.InsertFederationErrors(rows[i : i+1]); err != nil {
				failed++
				streak++
			} else {
				streak = 0
			}
		}
		slog.Warn("federation error log: write failed", "rows", len(rows), "failed", failed, "err", err)
	}
}

// ScrubIPs replaces the IP addresses (with or without a port) in s with
// "[ip]". エラー文には接続先の IP が入ることがある (`dial tcp 192.0.2.1:443: ...`)。
// IP は残さない決まりなので、文を残す前に消す。
//
// IPv4 は前後の文字に関わらず探す (`addr:192.0.2.1`、`cafe.192.0.2.1`、
// `192.0.2.1abc` も消す)。IPv6 は 16 進とコロンの並びを切り出し、前後の句読点を
// 外して読めれば消す。版の番号のような 4 つ組の数 (`1.2.3.4`) も消えるが、IP を
// 残すよりよい。
func ScrubIPs(s string) string {
	s = ipv4Re.ReplaceAllStringFunc(s, func(m string) string {
		if _, err := netip.ParseAddr(m); err == nil {
			return "[ip]"
		}
		return m
	})
	var out strings.Builder
	changed := false
	for i := 0; i < len(s); {
		if !isAddrByte(s[i]) {
			out.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && isAddrByte(s[j]) {
			j++
		}
		tok := s[i:j]
		if pre, post, ok := findIPv6(tok); ok {
			out.WriteString(pre)
			out.WriteString("[ip]")
			out.WriteString(post)
			changed = true
		} else {
			out.WriteString(tok)
		}
		i = j
	}
	if !changed {
		return s
	}
	return out.String()
}

var ipv4Re = regexp.MustCompile(`[0-9]{1,3}(?:\.[0-9]{1,3}){3}`)

func isAddrByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '.' || c == ':'
}

// findIPv6 finds an IPv6 address in tok, a run of hex digits, dots and
// colons, after dropping the punctuation around it.
func findIPv6(tok string) (pre, post string, ok bool) {
	if strings.Count(tok, ":") < 2 {
		return "", "", false
	}
	start, end := 0, len(tok)
	for end > start && (tok[end-1] == '.' || tok[end-1] == ':') && !strings.HasSuffix(tok[start:end], "::") {
		end--
	}
	for start < end && tok[start] == '.' {
		start++
	}
	// "addr:2001:db8::1" のように語の後ろのコロンが付いた形 (コロン 1 つ) を外す。
	if start < end && tok[start] == ':' && !strings.HasPrefix(tok[start:end], "::") {
		start++
	}
	cand := tok[start:end]
	if a, err := netip.ParseAddr(cand); err == nil && a.Is6() {
		return tok[:start], tok[end:], true
	}
	return "", "", false
}
