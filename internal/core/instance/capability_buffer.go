package instance

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// CapabilityTarget is the narrow surface of the signature-capability store
// consumed by CapabilityBuffer. TouchTarget と同じ理由で切り出している
// (unit test がフルの repository を組まなくても済む)。
type CapabilityTarget interface {
	RecordInboundAlg(host, alg string, at time.Time) error
	RecordLDSignature(host string, at time.Time) error
	RecordEd25519Accepted(host string, at time.Time) error
	RecordEd25519Declared(host string, at time.Time) error
}

// InboundIPTarget stores the source IPs remote servers delivered from
// (repository.FederationInboundIPRepository, #4339).
type InboundIPTarget interface {
	RecordInboundIPs(host string, observations []repository.FederationInboundIPObservation) error
}

// InboundIPLoggingSource reads the instance meta to see whether IP logging
// (meta.enableIpLogging) is on (repository.MetaRepository, #4339).
type InboundIPLoggingSource interface {
	Fetch() (*model.Meta, error)
}

// InboundIPRetention is how long a recorded source IP of a remote server is
// kept after it was last seen (#4339). 毎日の掃除 (processors.CleanProcessor) が
// この値で消し、管理画面の説明もこの値を出す。1 人で運営しているサーバーでは、IP が
// 個人の自宅を指すことがあるため、利用者の IP (core/iplog.Retention) と同じ 90 日にする。
const InboundIPRetention = 90 * 24 * time.Hour

// maxInboundIPsPerHostPerFlush bounds how many distinct source IPs one host
// keeps in the pending map within a flush window (#4339).
//
// 相手が送り元の IP を散らしても、窓の中のメモリが膨らまないようにする。超えた分は
// その窓では数えない (次の窓で記録される)。
const maxInboundIPsPerHostPerFlush = 64

// capabilityObservation accumulates one host's observations within a flush
// window. ゼロ値の時刻は「その系統の観測がこの窓では無かった」を表し、flush 時に
// 書き込みをスキップする判定に使う。
type capabilityObservation struct {
	inboundAlg        string
	inboundAt         time.Time
	ldSignatureAt     time.Time
	ed25519AcceptedAt time.Time
	ed25519DeclaredAt time.Time
	// inboundIPs は署名を確かめた受信の送り元の IP ごとの観測 (#4339)。nil は観測無し。
	inboundIPs map[string]*repository.FederationInboundIPObservation
}

// CapabilityBuffer coalesces high-frequency signature observations into at most
// one DB write per host per系統 per flush interval (#2393).
//
// inbound は同一 remote host から大量に来るため、観測のたびに UPDATE を撃つと
// TouchBuffer を入れて解消した drain time のボトルネック (#569) をそのまま再現
// してしまう。同じ縮退方式を踏襲する。
//
// TouchBuffer 本体を拡張せず別実装にしているのは、TouchBuffer が連合の hot path で
// 最も踏まれるコードで、pending の値型を time.Time から struct へ変える改造の
// リグレッションリスクが利得に見合わないため。
//
// Stop しないと bg goroutine がリークするので、上位は shutdown フローで Close()
// を必ず呼ぶ前提 (TouchBuffer と同じ)。
type CapabilityBuffer struct {
	target   CapabilityTarget
	ipTarget InboundIPTarget
	// ipLogging は IP の記録の設定 (meta.enableIpLogging) の読み出し元 (#4339)。
	ipLogging InboundIPLoggingSource
	clock     func() time.Time
	mu        sync.Mutex
	pending   map[string]*capabilityObservation
	stopCh    chan struct{}
	doneCh    chan struct{}
	flushIn   time.Duration
	// started=true は Start() が既に bg goroutine を起動済であることを表す。
	// Close は started=false なら doneCh を待たずに pending だけ flush する
	// (TouchBuffer が #580 で踏んだ deadlock と同じ穴を塞ぐ)。
	started atomic.Bool
	// closed=true の後の観測は、積んだその場で flush する (閉じた後の pending は
	// 誰も flush しない、#3662)。mu で守る。
	closed bool
	// writeMu は flushOnce の取り出しから書き込みまでを直列にする。閉じた後の
	// その場の flush と、Close の最後の flush が並行すると、古い観測を持つ側が
	// 後から着いて新しい値を上書きしうる (upsert は時刻を比べない)。直列にすれば、
	// 後に取り出した側が必ず新しい値を持ち、後に書く (#3662)。
	writeMu sync.Mutex
}

// NewCapabilityBuffer returns a buffer that flushes every flushInterval.
// flushInterval = 0 は default 1s 扱い (TouchBuffer と同じ)。
func NewCapabilityBuffer(target CapabilityTarget, flushInterval time.Duration) *CapabilityBuffer {
	if flushInterval <= 0 {
		flushInterval = time.Second
	}
	return &CapabilityBuffer{
		target:  target,
		clock:   time.Now,
		pending: make(map[string]*capabilityObservation),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
		flushIn: flushInterval,
	}
}

// Start spawns the background flush goroutine. 二度目以降の呼び出しは
// 何もせずに return する (idempotent)。
func (b *CapabilityBuffer) Start(ctx context.Context) {
	if !b.started.CompareAndSwap(false, true) {
		return
	}
	go b.runLoop(ctx)
}

// Close stops the background flush goroutine and triggers a final flush.
// Start を呼ばずに Close した場合は doneCh を待たずに pending を best-effort で
// flush して return する。
func (b *CapabilityBuffer) Close() {
	b.markClosed()
	if !b.started.Load() {
		b.flushOnce()
		return
	}
	select {
	case <-b.stopCh:
		return
	default:
	}
	close(b.stopCh)
	<-b.doneCh
}

// ObserveInboundAlg records the key type of a verified inbound HTTP Signature.
// per-request で呼ばれる hot path。
func (b *CapabilityBuffer) ObserveInboundAlg(host, alg string) {
	if b == nil || host == "" || alg == "" {
		return
	}
	b.withPending(host, func(obs *capabilityObservation) {
		obs.inboundAlg = alg
		obs.inboundAt = b.clock()
	})
}

// ObserveLDSignature records that an LD-Signature-bearing activity arrived.
func (b *CapabilityBuffer) ObserveLDSignature(host string) {
	if b == nil || host == "" {
		return
	}
	b.withPending(host, func(obs *capabilityObservation) {
		obs.ldSignatureAt = b.clock()
	})
}

// ObserveEd25519Accepted records that an Ed25519-signed delivery was accepted.
func (b *CapabilityBuffer) ObserveEd25519Accepted(host string) {
	if b == nil || host == "" {
		return
	}
	b.withPending(host, func(obs *capabilityObservation) {
		obs.ed25519AcceptedAt = b.clock()
	})
}

// SetInboundIPTarget wires where the source IPs of verified deliveries are
// written and where the IP logging setting is read (#4339). A nil target or
// source keeps them unrecorded. Call it before Start.
func (b *CapabilityBuffer) SetInboundIPTarget(t InboundIPTarget, logging InboundIPLoggingSource) {
	b.ipTarget = t
	b.ipLogging = logging
}

// inboundIPLoggingEnabled reports whether IP logging is on.
//
// 利用者の IP の記録 (core/iplog) と同じ設定に従う。運営者が IP を記録しないと決めたら、
// サーバーの配送元の IP も記録しない。読めないときも記録しない側に倒す (iplog と同じ)。
// 渡すのは TTL 付きの CachedMetaRepository なので、観測のたびに DB へは行かない。
func (b *CapabilityBuffer) inboundIPLoggingEnabled() bool {
	if b.ipLogging == nil {
		return false
	}
	m, err := b.ipLogging.Fetch()
	return err == nil && m != nil && m.EnableIPLogging
}

// ObserveInboundIP records that host delivered from ip, after the delivery's
// signature was verified (#4339). ip is expected normalized
// (misc/ipnorm.Normalize); an empty host or ip is ignored.
func (b *CapabilityBuffer) ObserveInboundIP(host, ip string) {
	if b == nil || host == "" || ip == "" || !b.inboundIPLoggingEnabled() {
		return
	}
	b.withPending(host, func(obs *capabilityObservation) {
		now := b.clock()
		if obs.inboundIPs == nil {
			obs.inboundIPs = make(map[string]*repository.FederationInboundIPObservation)
		}
		o, ok := obs.inboundIPs[ip]
		if !ok {
			if len(obs.inboundIPs) >= maxInboundIPsPerHostPerFlush {
				return
			}
			o = &repository.FederationInboundIPObservation{IP: ip, FirstSeen: now}
			obs.inboundIPs[ip] = o
		}
		o.LastSeen = now
		o.Count++
	})
}

// RecordEd25519Declared records that host's actor published an Ed25519 key.
// It satisfies federation.SignatureCapabilityDeclarer and only buffers the
// observation, so it never fails. It ignores at and records the time of the
// last observation in the window with the buffer's clock, like the other
// signals.
//
// 以前は actor を取り直すたびに同期に upsert していた。同じホストの利用者の
// 取り直しが同じ行に集まり、毎回時刻だけを書き換えていたので、他の系統と同じく
// 窓ごとに 1 回にまとめる (#4334)。
func (b *CapabilityBuffer) RecordEd25519Declared(host string, _ time.Time) error {
	if b == nil || host == "" {
		return nil
	}
	b.withPending(host, func(obs *capabilityObservation) {
		obs.ed25519DeclaredAt = b.clock()
	})
	return nil
}

// FlushNow drains the pending map and applies updates synchronously.
// Test 用。production 経路は runLoop が定期 flush する。
func (b *CapabilityBuffer) FlushNow() {
	b.flushOnce()
}

// withPending applies one observation to host's pending entry. After Close
// it flushes the pending map at once, since nothing else would.
func (b *CapabilityBuffer) withPending(host string, apply func(*capabilityObservation)) {
	b.mu.Lock()
	obs, ok := b.pending[host]
	if !ok {
		obs = &capabilityObservation{}
		b.pending[host] = obs
	}
	apply(obs)
	closed := b.closed
	b.mu.Unlock()
	if closed {
		b.flushOnce()
	}
}

func (b *CapabilityBuffer) runLoop(ctx context.Context) {
	defer close(b.doneCh)
	ticker := time.NewTicker(b.flushIn)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			b.markClosed()
			b.flushOnce()
			return
		case <-b.stopCh:
			b.flushOnce()
			return
		case <-ticker.C:
			b.flushOnce()
		}
	}
}

// flushOnce drains the pending map and writes each observed signal.
//
// 系統ごとに別メソッドを呼ぶのは、repository 側が「観測した系統の列だけ」を更新
// する部分 upsert になっているため。窓内で観測されなかった系統を呼ばないことで、
// 既存の記録を消さずに済む。
func (b *CapabilityBuffer) flushOnce() {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	if len(b.pending) == 0 {
		b.mu.Unlock()
		return
	}
	pending := b.pending
	b.pending = make(map[string]*capabilityObservation, len(pending))
	b.mu.Unlock()

	for host, obs := range pending {
		b.write(host, obs)
	}
}

// markClosed makes later observations bypass the pending map. 最後の flush
// より前に呼ぶこと。
func (b *CapabilityBuffer) markClosed() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
}

// write records each signal observed in obs for host.
func (b *CapabilityBuffer) write(host string, obs *capabilityObservation) {
	// 配送元の IP は書き込み先が別なので、署名方式の target が無くても書く。
	b.writeInboundIPs(host, obs)
	if b.target == nil {
		return
	}
	if !obs.inboundAt.IsZero() {
		if err := b.target.RecordInboundAlg(host, obs.inboundAlg, obs.inboundAt); err != nil {
			slog.Warn("signature capability flush failed", "host", host, "signal", "inboundAlg", "err", err)
		}
	}
	if !obs.ldSignatureAt.IsZero() {
		if err := b.target.RecordLDSignature(host, obs.ldSignatureAt); err != nil {
			slog.Warn("signature capability flush failed", "host", host, "signal", "ldSignature", "err", err)
		}
	}
	if !obs.ed25519AcceptedAt.IsZero() {
		if err := b.target.RecordEd25519Accepted(host, obs.ed25519AcceptedAt); err != nil {
			slog.Warn("signature capability flush failed", "host", host, "signal", "ed25519Accepted", "err", err)
		}
	}
	if !obs.ed25519DeclaredAt.IsZero() {
		if err := b.target.RecordEd25519Declared(host, obs.ed25519DeclaredAt); err != nil {
			slog.Warn("signature capability flush failed", "host", host, "signal", "ed25519Declared", "err", err)
		}
	}
}

// writeInboundIPs writes the source IPs observed for host in the window.
func (b *CapabilityBuffer) writeInboundIPs(host string, obs *capabilityObservation) {
	if b.ipTarget == nil || len(obs.inboundIPs) == 0 {
		return
	}
	list := make([]repository.FederationInboundIPObservation, 0, len(obs.inboundIPs))
	for _, o := range obs.inboundIPs {
		list = append(list, *o)
	}
	if err := b.ipTarget.RecordInboundIPs(host, list); err != nil {
		slog.Warn("signature capability flush failed", "host", host, "signal", "inboundIP", "err", err)
	}
}
