package event

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// silentProxy forwards TCP connections to Redis. It can make the connections
// silent: from then on it reads and drops whatever either side sends, without
// closing anything, so writes keep succeeding and no reply ever comes (a
// half-open connection). It can also hold what Redis sends back on a
// connection and pass it on later (a slow answer). It also counts the barriers
// (confirmSubscribed) the clients send.
type silentProxy struct {
	ln     net.Listener
	target string

	mu sync.Mutex
	// silentOnSubscribe makes the connections accepted from now on silent once
	// the client sends SUBSCRIBE / UNSUBSCRIBE (the connection is set up, then
	// stops answering).
	silentOnSubscribe bool
	// holdOnSubscribe makes the connections accepted from now on hold Redis'
	// replies once the client sends SUBSCRIBE / UNSUBSCRIBE, until releaseAll.
	holdOnSubscribe bool
	conns           []*proxyConn
	closed          bool

	barriers atomic.Int64
	// delayNextBarrier, when positive, makes the connection that sends the next
	// barrier hold Redis' replies for that long (once).
	delayNextBarrier atomic.Int64
}

type proxyConn struct {
	client, server    net.Conn
	silent            atomic.Bool
	silentOnSubscribe bool
	holdOnSubscribe   bool

	// holdMu は Redis から client への書き込みと、保留した分の書き出しを順に並べる。
	holdMu  sync.Mutex
	held    bool
	pending []byte
}

func (pc *proxyConn) hold() {
	pc.holdMu.Lock()
	pc.held = true
	pc.holdMu.Unlock()
}

// release passes on what was held and stops holding, also on later
// SUBSCRIBE / UNSUBSCRIBE (the barrier is an UNSUBSCRIBE too).
func (pc *proxyConn) release() {
	pc.holdMu.Lock()
	defer pc.holdMu.Unlock()
	if len(pc.pending) > 0 {
		_, _ = pc.client.Write(pc.pending)
	}
	pc.pending = nil
	pc.held = false
	pc.holdOnSubscribe = false
}

// holdOnSubscribeNow starts holding when the client sent SUBSCRIBE /
// UNSUBSCRIBE and the connection is set to hold then.
func (pc *proxyConn) holdOnSubscribeNow() {
	pc.holdMu.Lock()
	defer pc.holdMu.Unlock()
	if pc.holdOnSubscribe {
		pc.held = true
	}
}

// toClient writes b to the client, or keeps it while held.
func (pc *proxyConn) toClient(b []byte) error {
	pc.holdMu.Lock()
	defer pc.holdMu.Unlock()
	if pc.held {
		pc.pending = append(pc.pending, b...)
		return nil
	}
	_, err := pc.client.Write(b)
	return err
}

func newSilentProxy(t *testing.T, target string) *silentProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &silentProxy{ln: ln, target: target}
	go p.serve()
	t.Cleanup(p.close)
	return p
}

func (p *silentProxy) addr() string { return p.ln.Addr().String() }

func (p *silentProxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		s, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = c.Close()
			continue
		}
		pc := &proxyConn{client: c, server: s}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = c.Close()
			_ = s.Close()
			return
		}
		pc.silentOnSubscribe = p.silentOnSubscribe
		pc.holdOnSubscribe = p.holdOnSubscribe
		p.conns = append(p.conns, pc)
		p.mu.Unlock()
		go p.pipe(pc, c, s, true)
		go p.pipe(pc, s, c, false)
	}
}

// pipe copies from src to dst until src fails, dropping the bytes while pc is
// silent. A side that ends closes both (a normal disconnection).
func (p *silentProxy) pipe(pc *proxyConn, src, dst net.Conn, fromClient bool) {
	defer func() {
		_ = src.Close()
		_ = dst.Close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if fromClient {
				barriers := bytes.Count(buf[:n], []byte("\x00barrier\x00"))
				p.barriers.Add(int64(barriers))
				sub := bytes.Contains(bytes.ToLower(buf[:n]), []byte("subscribe"))
				if pc.silentOnSubscribe && sub {
					pc.silent.Store(true)
				}
				if sub {
					pc.holdOnSubscribeNow()
				}
				if d := p.delayNextBarrier.Load(); barriers > 0 && d > 0 && p.delayNextBarrier.CompareAndSwap(d, 0) {
					pc.hold()
					time.AfterFunc(time.Duration(d), pc.release)
				}
			}
			if !pc.silent.Load() {
				var werr error
				if fromClient {
					_, werr = dst.Write(buf[:n])
				} else {
					werr = pc.toClient(buf[:n])
				}
				if werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// silenceExisting makes the open connections half-open. New ones still work.
func (p *silentProxy) silenceExisting() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.silent.Store(true)
	}
}

// silenceAllOnSubscribe makes the open connections half-open, and every later
// one once it is set up and sends SUBSCRIBE / UNSUBSCRIBE.
func (p *silentProxy) silenceAllOnSubscribe() {
	p.mu.Lock()
	p.silentOnSubscribe = true
	p.mu.Unlock()
	p.silenceExisting()
}

// holdNewOnSubscribe makes every later connection hold Redis' replies once it
// sends SUBSCRIBE / UNSUBSCRIBE, until releaseAll.
func (p *silentProxy) holdNewOnSubscribe() {
	p.mu.Lock()
	p.holdOnSubscribe = true
	p.mu.Unlock()
}

// releaseAll passes on what every connection held and stops holding.
func (p *silentProxy) releaseAll() {
	p.mu.Lock()
	p.holdOnSubscribe = false
	conns := slices.Clone(p.conns)
	p.mu.Unlock()
	for _, c := range conns {
		c.release()
	}
}

// killExisting closes the open connections (as CLIENT KILL does).
func (p *silentProxy) killExisting() {
	p.mu.Lock()
	conns := p.conns
	p.conns = nil
	p.mu.Unlock()
	for _, c := range conns {
		_ = c.client.Close()
		_ = c.server.Close()
	}
}

func (p *silentProxy) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	_ = p.ln.Close()
	p.killExisting()
}

// newProxiedService returns a PubSubService whose Redis connections go
// through a silentProxy.
func newProxiedService(t *testing.T, prefix string) (*PubSubService, *silentProxy) {
	t.Helper()
	proxy := newSilentProxy(t, testRedis.Addr)
	client := redis.NewClient(&redis.Options{Addr: proxy.addr()})
	t.Cleanup(func() { _ = client.Close() })
	svc := NewPubSubService(client, prefix)
	t.Cleanup(func() { _ = svc.Close() })
	return svc, proxy
}

// pingCounter counts the PING commands a client sends on its regular
// connections. PubSub commands (and go-redis' health check PING on the
// subscription connection) do not pass process hooks.
type pingCounter struct{ n atomic.Int64 }

func (h *pingCounter) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *pingCounter) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "ping" {
			h.n.Add(1)
		}
		return next(ctx, cmd)
	}
}
func (h *pingCounter) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func recreations(svc *PubSubService) uint64 {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.recreations
}

// TestPubSubService_HalfOpenConnectionIsReplaced pins #4295: when the
// subscription connection takes writes but never answers, the service notices
// within the probe interval plus two unanswered barriers, replaces the
// connection, delivers again, reports the possible loss to the overflow
// functions, and leaves no receive goroutine of the old connection behind.
//
// go-redis の health check は PING の書き込みが失敗したときだけ繋ぎ直すので、
// この接続では繋ぎ直さない (直す前は、配信が止まったままだった)。
func TestPubSubService_HalfOpenConnectionIsReplaced(t *testing.T) {
	svc, proxy := newProxiedService(t, "halfopen4295:")
	svc.probeInterval = 2 * time.Second
	svc.confirmTimeout = 200 * time.Millisecond
	ctx := context.Background()

	var got, lost atomic.Int32
	_ = svc.SubscribeWithOverflow(ctx, "x", func([]byte) { got.Add(1) }, func() { lost.Add(1) })
	var plain atomic.Int32
	_ = svc.Subscribe(ctx, "y", func([]byte) { plain.Add(1) })
	require.Equal(t, int64(1), publishRaw(t, svc, "x"))
	require.Eventually(t, func() bool { return got.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, int32(0), lost.Load())
	require.Equal(t, int32(1), svc.receivers.Load())

	proxy.silenceExisting()
	start := time.Now()
	// Redis はまだ購読していると数える (送った先がある) のに、届かない。
	require.Equal(t, int64(1), publishRaw(t, svc, "x"))
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, int32(1), got.Load(), "前提: 半開きの接続には届かない")

	require.Eventually(t, func() bool { return recreations(svc) == 1 }, 6*time.Second, 5*time.Millisecond,
		"半開きの接続を作り直さない")
	elapsed := time.Since(start)
	t.Logf("replaced after %s", elapsed)
	// 気付くまでの上限は、確かめる間隔 + 応答を待つ上限 × 3 (2000 + 600ms) と、
	// 通常の接続での PING の 1 往復。1 回目の応答が無かった後に間隔を置いて確かめ
	// 直すと、間隔の分 (2000ms) 遅れて 4.6 秒を超える。
	assert.Less(t, elapsed, 3600*time.Millisecond, "半開きに気付くのが遅い (%s)", elapsed)
	require.Eventually(t, func() bool {
		return numSub(t, svc, "x") == 1 && numSub(t, svc, "y") == 1
	}, 3*time.Second, 10*time.Millisecond, "作り直した後に購読し直さない")
	// 購読し直した直後の PUBLISH は、届かないことがある (#4446、CI と手元で 1 回ずつ)。
	// numSub が数えた受け手が、閉じかけの古い接続 (Redis から外れる前) のことがあるため。
	// 受け手の数ではなく、届いたことで確かめる。届くまで送り直すので、届いた数は「1 以上」
	// で見る。条件の関数は別の goroutine で動くので、require を使う publishRaw は呼ばない。
	publish := func(channel string) {
		_, _ = testRedis.Client.Publish(context.Background(), svc.channel(channel), `"x"`).Result()
	}
	require.Eventually(t, func() bool { publish("x"); return got.Load() >= 2 }, 3*time.Second, 50*time.Millisecond,
		"作り直した後に届かない")
	require.Eventually(t, func() bool { publish("y"); return plain.Load() >= 1 }, 3*time.Second, 50*time.Millisecond,
		"作り直した後に届かない")
	require.Eventually(t, func() bool { return lost.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"作り直した後に溢れの関数を呼ばない")
	assert.Eventually(t, func() bool { return svc.receivers.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"古い接続の受信の goroutine が残った")

	// 作り直した後も、購読と解除は効く。
	var after atomic.Int32
	unsub := svc.Subscribe(ctx, "after", func([]byte) { after.Add(1) })
	assert.Equal(t, int64(1), publishRaw(t, svc, "after"))
	assert.Eventually(t, func() bool { return after.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	unsub()
	assert.Eventually(t, func() bool { return numSub(t, svc, "after") == 0 }, 2*time.Second, 10*time.Millisecond)
	// 新しい接続が応答している間は、もう作り直さない。
	time.Sleep(svc.probeInterval + time.Second)
	assert.Equal(t, uint64(1), recreations(svc))
	assert.Equal(t, int32(1), lost.Load())

	require.NoError(t, svc.Close())
	assert.Eventually(t, func() bool { return svc.receivers.Load() == 0 }, 2*time.Second, 10*time.Millisecond,
		"Close の後も受信の goroutine が残った")
}

// TestPubSubService_UnansweringRedisIsNotReplacedTightly pins that while every
// new connection stops answering once it is set up, the service replaces the
// connection with growing intervals instead of after every pair of unanswered
// barriers.
func TestPubSubService_UnansweringRedisIsNotReplacedTightly(t *testing.T) {
	svc, proxy := newProxiedService(t, "silentsub4295:")
	svc.probeInterval = 100 * time.Millisecond
	svc.confirmTimeout = 30 * time.Millisecond
	ctx := context.Background()
	_ = svc.Subscribe(ctx, "x", func([]byte) {})
	require.Equal(t, int64(1), numSub(t, svc, "x"))

	proxy.silenceAllOnSubscribe()
	var times []time.Time
	last := recreations(svc)
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if n := recreations(svc); n != last {
			last = n
			times = append(times, time.Now())
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Logf("replaced %d times", last)
	// 間隔を空けないと、応答を待つ 30ms の 2 回ごと (2.5 秒で 30 回以上) に作り直す。
	// 空けると 100ms、200ms、400ms、800ms と広がり、2.5 秒で 5 回ほど。
	require.GreaterOrEqual(t, last, uint64(2), "前提: 応答しない接続を作り直した")
	assert.LessOrEqual(t, last, uint64(8), "応答しない Redis に、接続を詰めて張り直した")
	if len(times) >= 3 {
		gap1 := times[1].Sub(times[0])
		gap2 := times[len(times)-1].Sub(times[len(times)-2])
		assert.Greater(t, gap2, gap1, "作り直しの間隔が広がらない (%s → %s)", gap1, gap2)
	}
	assert.Eventually(t, func() bool { return svc.receivers.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"作り直すたびに受信の goroutine が残った")
}

// TestPubSubService_ReconnectReportsLoss pins that when go-redis reconnects by
// itself (the connection was closed, as on a Redis restart or CLIENT KILL),
// delivery resumes as before, the connection is not replaced, and the overflow
// functions are called once the channel is subscribed again: messages
// published while the connection was gone never arrive.
func TestPubSubService_ReconnectReportsLoss(t *testing.T) {
	svc, proxy := newProxiedService(t, "reconnloss4295:")
	ctx := context.Background()
	var got, lost atomic.Int32
	_ = svc.SubscribeWithOverflow(ctx, "x", func([]byte) { got.Add(1) }, func() { lost.Add(1) })
	require.Equal(t, int64(1), numSub(t, svc, "x"))
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, int32(0), lost.Load(), "前提: 最初の購読では呼ばない")

	proxy.killExisting()
	require.Eventually(t, func() bool {
		if publishRaw(t, svc, "x") == 0 {
			return false
		}
		return got.Load() > 0
	}, 10*time.Second, 50*time.Millisecond, "繋ぎ直した後に届かない")
	assert.Eventually(t, func() bool { return lost.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"繋ぎ直した後に溢れの関数を呼ばない")
	assert.Equal(t, uint64(0), recreations(svc), "普通の切断で接続を作り直した")
	assert.Equal(t, int32(1), svc.receivers.Load())
}

// TestPubSubService_IdleProbe pins when the idle check is sent: once per probe
// interval while topics are subscribed and nothing arrives, and not while
// nothing is subscribed or messages keep arriving.
func TestPubSubService_IdleProbe(t *testing.T) {
	svc, proxy := newProxiedService(t, "probe4295:")
	svc.probeInterval = 100 * time.Millisecond
	ctx := context.Background()
	unsub := svc.Subscribe(ctx, "x", func([]byte) {})

	base := proxy.barriers.Load()
	time.Sleep(time.Second)
	idle := proxy.barriers.Load() - base
	t.Logf("barriers while idle: %d", idle)
	assert.GreaterOrEqual(t, idle, int64(5), "待機中に接続を確かめない")
	assert.LessOrEqual(t, idle, int64(12), "確かめる間隔より多く送った")

	// メッセージが届き続けている間は送らない。
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				_ = testRedis.Client.Publish(context.Background(), svc.channel("x"), "1").Err()
			}
		}
	}()
	time.Sleep(150 * time.Millisecond)
	base = proxy.barriers.Load()
	time.Sleep(time.Second)
	busy := proxy.barriers.Load() - base
	close(stop)
	<-done
	assert.LessOrEqual(t, busy, int64(1), "メッセージが届いている間も確かめた (%d 回)", busy)

	// 何も購読していない間も送らない (解除の周の 1 回を除く)。
	unsub()
	require.Eventually(t, func() bool { return numSub(t, svc, "x") == 0 }, 2*time.Second, 10*time.Millisecond)
	time.Sleep(150 * time.Millisecond)
	base = proxy.barriers.Load()
	time.Sleep(time.Second)
	none := proxy.barriers.Load() - base
	assert.LessOrEqual(t, none, int64(1), "何も購読していないのに確かめた (%d 回)", none)
}

// TestPubSubService_WriteFailureIsNotHalfOpen pins that a barrier whose write
// fails (Redis is down) does not count towards replacing the connection:
// go-redis replaces a connection it cannot write to by itself.
func TestPubSubService_WriteFailureIsNotHalfOpen(t *testing.T) {
	var fail atomic.Bool
	client := redis.NewClient(&redis.Options{
		Addr:       testRedis.Addr,
		MaxRetries: -1,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if fail.Load() {
				return nil, errors.New("injected dial failure")
			}
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &failWhileConn{Conn: c, fail: &fail}, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })
	pings := &pingCounter{}
	client.AddHook(pings)
	svc := NewPubSubService(client, "writefail4295:")
	t.Cleanup(func() { _ = svc.Close() })
	svc.probeInterval = 50 * time.Millisecond
	svc.confirmTimeout = 50 * time.Millisecond
	_ = svc.Subscribe(context.Background(), "x", func([]byte) {})
	require.Equal(t, int64(1), numSub(t, svc, "x"))

	fail.Store(true)
	time.Sleep(time.Second)
	assert.Equal(t, uint64(0), recreations(svc), "書き込めない接続を、半開きとして作り直した")
	// 書き込めないのは半開きではないので、通常の接続で Redis を確かめる段にも進まない。
	assert.Zero(t, pings.n.Load(), "書き込めない印を応答なしと数え、作り直す前の PING まで進んだ")
	fail.Store(false)
	assert.Eventually(t, func() bool { return numSub(t, svc, "x") == 1 }, 5*time.Second, 20*time.Millisecond)
}

// failWhileConn fails every write while fail is set, closing the connection.
type failWhileConn struct {
	net.Conn
	fail *atomic.Bool
}

func (c *failWhileConn) Write(b []byte) (int, error) {
	if c.fail.Load() {
		_ = c.Conn.Close()
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(b)
}

// TestPubSubService_LossIsReportedOnceResubscribed pins that after the
// connection is replaced, the overflow functions are called only once Redis
// answered the SUBSCRIBE on the new connection, not when it is replaced.
//
// 効く前に呼ぶと、捨てた後に読み直したキャッシュへ、まだ届かない通知の分が古い
// まま残りうる。
func TestPubSubService_LossIsReportedOnceResubscribed(t *testing.T) {
	svc, proxy := newProxiedService(t, "lossafter4295:")
	svc.probeInterval = 100 * time.Millisecond
	svc.confirmTimeout = 400 * time.Millisecond
	ctx := context.Background()
	var lost atomic.Int32
	_ = svc.SubscribeWithOverflow(ctx, "x", func([]byte) {}, func() { lost.Add(1) })
	require.Equal(t, int64(1), numSub(t, svc, "x"))

	// 新しい接続の SUBSCRIBE の応答を保留する。
	proxy.holdNewOnSubscribe()
	proxy.silenceExisting()
	require.Eventually(t, func() bool { return recreations(svc) == 1 }, 3*time.Second, 5*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, int32(0), lost.Load(), "新しい接続で購読が効く前に溢れの関数を呼んだ")

	proxy.releaseAll()
	assert.Eventually(t, func() bool { return lost.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"購読が効いた後に溢れの関数を呼ばない")
	// 解放した後の印には、新しい接続がそのまま応答する (作り直しは 1 回のまま)。
	time.Sleep(5 * svc.probeInterval)
	assert.Equal(t, uint64(1), recreations(svc))
	assert.Equal(t, int32(1), lost.Load())
}

// TestPubSubService_OneSlowAnswerIsNotHalfOpen pins that a single barrier
// answered late (Redis was busy for a moment) does not replace the
// connection: only unansweredBeforeRecreate unanswered barriers in a row do.
func TestPubSubService_OneSlowAnswerIsNotHalfOpen(t *testing.T) {
	svc, proxy := newProxiedService(t, "slowonce4295:")
	svc.probeInterval = 200 * time.Millisecond
	svc.confirmTimeout = 500 * time.Millisecond
	ctx := context.Background()
	_ = svc.Subscribe(ctx, "x", func([]byte) {})
	require.Equal(t, int64(1), numSub(t, svc, "x"))

	// 次の印からの応答を、待つ上限の 2.5 倍 (1250ms) 遅らせる。すぐ送る 2 回目の印も
	// 上限 (1000ms) で諦めるが、PING の後に送る 3 回目の印は、遅らせた分と一緒に上限の
	// うちに (250ms の余裕で) 届く。1 回目で PING へ進むと、2 回目にあたる印も上限
	// (1000ms、遅らせた分より 250ms 前) で諦めて作り直す。
	proxy.delayNextBarrier.Store(int64(1250 * time.Millisecond))
	var sawDegraded bool
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.mu.Lock()
		sawDegraded = sawDegraded || svc.degraded
		svc.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	require.Zero(t, proxy.delayNextBarrier.Load(), "前提: 印の応答を遅らせた")
	require.True(t, sawDegraded, "前提: 1 回目の印は上限のうちに応答しなかった")
	assert.Equal(t, uint64(0), recreations(svc), "1 回だけ遅れた応答で接続を作り直した")
}

// TestPubSubService_RepliesOfAReplacedConnectionAreIgnored pins that a
// subscription reply read from a PubSub that is no longer the current one
// (the old connection after recreate) changes nothing.
func TestPubSubService_RepliesOfAReplacedConnectionAreIgnored(t *testing.T) {
	svc := NewPubSubService(testRedis.Client, "oldconn4295:")
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	var lost atomic.Int32
	_ = svc.SubscribeWithOverflow(ctx, "x", func([]byte) {}, func() { lost.Add(1) })
	ch := svc.channel("x")

	old := testRedis.Client.Subscribe(ctx)
	t.Cleanup(func() { _ = old.Close() })
	svc.onSubscription(old, &redis.Subscription{Kind: "subscribe", Channel: ch, Count: 1})
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, int32(0), lost.Load(), "古い接続の応答を、繋ぎ直しとして数えた")

	// 前提: 今の接続から届いた同じ応答は、繋ぎ直しとして数える。
	svc.mu.Lock()
	cur := svc.ps
	svc.mu.Unlock()
	svc.onSubscription(cur, &redis.Subscription{Kind: "subscribe", Channel: ch, Count: 1})
	assert.Eventually(t, func() bool { return lost.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
}

// TestPubSubService_UnreachableRedisIsNotTriedPerChannel pins that while the
// connection cannot be set up, a round sending channels again stops at the
// first failure instead of trying every channel (go-redis dials for each one).
func TestPubSubService_UnreachableRedisIsNotTriedPerChannel(t *testing.T) {
	var fail atomic.Bool
	var dials atomic.Int64
	client := redis.NewClient(&redis.Options{
		Addr:       testRedis.Addr,
		MaxRetries: -1,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials.Add(1)
			if fail.Load() {
				return nil, errors.New("injected dial failure")
			}
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &failWhileConn{Conn: c, fail: &fail}, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })
	svc := NewPubSubService(client, "unreach4295:")
	t.Cleanup(func() { _ = svc.Close() })
	svc.confirmTimeout = 50 * time.Millisecond
	ctx := context.Background()
	_ = svc.Subscribe(ctx, "warm", func([]byte) {})

	fail.Store(true)
	const topics = 100
	for i := range topics {
		_ = svc.Subscribe(ctx, "t"+strconv.Itoa(i), func([]byte) {})
	}
	// 全部が送り直しの待ちに入るのを待ってから数える。
	require.Eventually(t, func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return len(svc.unconfirmed) >= topics && len(svc.dirty) == 0 && len(svc.waiting) == 0
	}, 5*time.Second, 5*time.Millisecond, "前提: 全チャネルが送り直しの待ちに入った")
	base := dials.Load()
	time.Sleep(2500 * time.Millisecond)
	n := dials.Load() - base
	t.Logf("dials in 2.5s: %d", n)
	// go-redis の受信は自分で張り直しを試み続ける (2.5 秒で 30〜60 回ほど)。1 つずつ
	// 試すと、送り直しの周 (1 秒ごと) のたびにチャネルの数 (100 以上) だけ増える。
	assert.Less(t, n, int64(120), "繋がらない間に、チャネルごとに接続を試みた (%d 回)", n)
}

// TestPubSubService_StaleLostEntryDoesNotHideReconnect pins that a topic
// recorded as lost by an earlier recreate but subscribed again since (a new
// topic of the same channel) is judged like any other reply, and that
// unsubscribing forgets the record.
func TestPubSubService_StaleLostEntryDoesNotHideReconnect(t *testing.T) {
	svc := NewPubSubService(testRedis.Client, "stalelost4295:")
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	var lost atomic.Int32
	_ = svc.SubscribeWithOverflow(ctx, "x", func([]byte) {}, func() { lost.Add(1) })
	ch := svc.channel("x")

	// 作り直した後、新しい接続の応答が届く前に解除されて張り直されたトピックの名残。
	svc.mu.Lock()
	svc.lost[ch] = &topicSubscription{}
	cur := svc.ps
	svc.mu.Unlock()
	// go-redis の繋ぎ直しで張り直された応答は、今のトピックの取りこぼし。
	svc.onSubscription(cur, &redis.Subscription{Kind: "subscribe", Channel: ch, Count: 1})
	assert.Eventually(t, func() bool { return lost.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"古いトピックの名残で、繋ぎ直しの取りこぼしを見逃した")

	// 解除したら名残を消す。
	unsub := svc.Subscribe(ctx, "y", func([]byte) {})
	svc.mu.Lock()
	svc.lost[svc.channel("y")] = svc.subs[svc.channel("y")]
	svc.mu.Unlock()
	unsub()
	svc.mu.Lock()
	_, kept := svc.lost[svc.channel("y")]
	svc.mu.Unlock()
	assert.False(t, kept, "解除したトピックを lost に残した")
}

// TestPubSubService_FailedBarrierWriteIsNotHalfOpen pins that barriers that
// cannot be written on the subscription connection, while Redis answers on
// regular connections, never replace it and do not count towards it: go-redis
// replaces a connection it cannot write to by itself. After the failed writes,
// one unanswered barrier is followed by an immediate one that is answered, so
// it never gets as far as checking Redis on a regular connection.
func TestPubSubService_FailedBarrierWriteIsNotHalfOpen(t *testing.T) {
	var failed atomic.Int64
	client := redis.NewClient(&redis.Options{
		Addr: testRedis.Addr,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &failBarrierConn{Conn: c, failed: &failed, failN: 3}, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })
	pings := &pingCounter{}
	client.AddHook(pings)
	svc := NewPubSubService(client, "barrierfail4295:")
	t.Cleanup(func() { _ = svc.Close() })
	svc.probeInterval = 50 * time.Millisecond
	svc.confirmTimeout = 50 * time.Millisecond
	_ = svc.Subscribe(context.Background(), "x", func([]byte) {})

	time.Sleep(time.Second)
	require.GreaterOrEqual(t, failed.Load(), int64(5), "前提: 印の書き込みが 3 回失敗し、応答の無い 1 回の後も送った")
	assert.Equal(t, uint64(0), recreations(svc), "書き込めない印を、半開きとして数えて作り直した")
	// 書き込めないのは半開きではないので、通常の接続で Redis を確かめる段にも進まない。
	assert.Zero(t, pings.n.Load(), "書き込めない印を応答なしと数え、作り直す前の PING まで進んだ")
}

// failBarrierConn fails the first failN writes that carry a barrier (counted
// in failed across connections), closing the connection, swallows the next
// one (written but never answered) and passes the later ones.
type failBarrierConn struct {
	net.Conn
	failed *atomic.Int64
	failN  int64
}

func (c *failBarrierConn) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("\x00barrier\x00")) {
		switch n := c.failed.Add(1); {
		case n <= c.failN:
			_ = c.Conn.Close()
			return 0, io.ErrClosedPipe
		case n == c.failN+1:
			return len(b), nil
		}
	}
	return c.Conn.Write(b)
}

// TestPubSubService_UnwritableBarrierAfterPingIsNotReplaced pins that when the
// barrier sent after a successful PING cannot be written, the connection is
// not replaced: go-redis replaces a connection it cannot write to by itself.
func TestPubSubService_UnwritableBarrierAfterPingIsNotReplaced(t *testing.T) {
	var armed atomic.Bool
	var barriers atomic.Int64
	client := redis.NewClient(&redis.Options{
		Addr: testRedis.Addr,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &scriptedBarrierConn{Conn: c, armed: &armed, n: &barriers}, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })
	svc := NewPubSubService(client, "unwritable4295:")
	t.Cleanup(func() { _ = svc.Close() })
	svc.probeInterval = 100 * time.Millisecond
	svc.confirmTimeout = 100 * time.Millisecond
	_ = svc.Subscribe(context.Background(), "x", func([]byte) {})
	require.Equal(t, int64(1), numSub(t, svc, "x"))

	armed.Store(true)
	require.Eventually(t, func() bool { return barriers.Load() >= 4 }, 3*time.Second, 5*time.Millisecond,
		"前提: PING の後の印まで送った")
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, uint64(0), recreations(svc), "PING の後の印を書き込めなかっただけで作り直した")
}

// scriptedBarrierConn, once armed, swallows the first two barriers (written
// but never answered) and fails the write of the third, closing the
// connection. Later writes pass.
type scriptedBarrierConn struct {
	net.Conn
	armed *atomic.Bool
	n     *atomic.Int64
}

func (c *scriptedBarrierConn) Write(b []byte) (int, error) {
	if !c.armed.Load() || !bytes.Contains(b, []byte("\x00barrier\x00")) {
		return c.Conn.Write(b)
	}
	switch c.n.Add(1) {
	case 1, 2:
		return len(b), nil
	case 3:
		_ = c.Conn.Close()
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(b)
}
