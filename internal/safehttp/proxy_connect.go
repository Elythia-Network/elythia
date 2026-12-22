package safehttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// proxy への CONNECT を、宛先のホスト名ではなく、こちらで解決して検査した IP へ送る
// (#4509)。
//
// net/http は CONNECT の宛先を要求の URL のホスト名のまま送り、差し替える口を持た
// ない (Transport.GetProxyConnectHeader は header だけ)。そこで、proxy への接続を
// 包み、net/http が書いた CONNECT の要求を、送る前に IP の宛先へ書き換える。
// 書き換えた後の応答は、そのまま net/http に読ませる。こうすると:
//
//   - IPv4/IPv6 の選択 (outgoingAddressFamily) が proxy 経由でも効く。proxy は名前を
//     引かず、こちらが選んだ IP へつなぐ
//   - 検査した IP にしか CONNECT しないので、proxy が名前を引き直すことによる DNS
//     rebinding の窓が閉じる
//   - 接続の使い回しの単位が proxy と宛先のホストの組であることも、proxyconnect の
//     失敗で次の proxy へ送り直す仕組み (ProxyFailover / RouteFailover) も、今のまま
//     (https の proxy は鍵の URL が http://<host>:<port> の形になるだけ)
//
// **proxy の Happy Eyeballs は使われない。** 名前を渡せば proxy が IPv4 と IPv6 を
// 選び直すが、IP を渡すと、選び直すのはこちらになる。次の IP が残っている間は、1 つの
// IP への CONNECT の答えを connectAttemptTimeout だけ待ち、来なければ次へ移る (直接
// つなぐときの 1 つの IP への接続の待ちと同じ長さ)。
//
// https の proxy は、net/http には http の proxy として渡し、TLS はこちらで張る。
// net/http に TLS を張らせると、CONNECT が暗号の中に入って書き換えられないため。
// 平文の http:// の宛先 (proxy へ URL をそのまま渡す形) と socks5 の proxy は書き換え
// ない (proxy が名前を引く)。

// connectHeadMax caps the size of a CONNECT request or response head handled
// here. net/http's own requests are a few hundred bytes.
const connectHeadMax = 64 << 10

// connectAttemptTimeout bounds the wait for the proxy's answer to CONNECT to
// one address while other addresses remain to be tried: the dial timeout of a
// direct connection (NewSSRFSafeTransport's net.Dialer).
const connectAttemptTimeout = 10 * time.Second

// connectTLSTimeout bounds the TLS handshake with an https proxy, as the
// transport's TLSHandshakeTimeout does for net/http's own handshakes.
const connectTLSTimeout = 10 * time.Second

// goURL returns the proxy URL handed to net/http: for an https proxy, the
// same URL with the http scheme and an explicit port, so that net/http writes
// CONNECT in clear to the connection this package wraps in TLS. Others are
// returned as they are.
func (ep proxyEndpoint) goURL() *url.URL {
	if ep.url.Scheme != "https" {
		return ep.url
	}
	u := *ep.url
	u.Scheme = "http"
	u.Host = ep.addr
	return &u
}

// pinsConnect reports whether connections to this proxy rewrite CONNECT.
func (ep proxyEndpoint) pinsConnect() bool {
	return ep.url.Scheme == "http" || ep.url.Scheme == "https"
}

// endpointByAddr returns the proxy whose dial address is addr.
func (p *proxyPool) endpointByAddr(addr string) (proxyEndpoint, bool) {
	for _, ep := range p.endpoints {
		if ep.addr == addr {
			return ep, true
		}
	}
	return proxyEndpoint{}, false
}

// resolveFunc resolves a destination host to the addresses to connect to, in
// the order to try them, after the address family filter and the SSRF check.
type resolveFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// proxyOpener opens one connection to a proxy (TCP, and TLS for an https
// proxy), ready for a CONNECT request.
type proxyOpener func(ctx context.Context) (net.Conn, error)

// openProxy returns how to open connections to ep with dial. tlsConfig is read
// when a connection is opened (callers may set Transport.TLSClientConfig after
// building the transport).
func (p *proxyPool) openProxy(ep proxyEndpoint, dial func(ctx context.Context, network, addr string) (net.Conn, error), network string, tlsConfig func() *tls.Config) proxyOpener {
	return func(ctx context.Context) (net.Conn, error) {
		conn, err := p.dial(ctx, dial, network, ep.addr)
		if err != nil {
			return nil, err
		}
		if ep.url.Scheme != "https" {
			return conn, nil
		}
		// net/http が https の proxy に張るのと同じ形の TLS (HTTP/2 は交渉しない)。
		// 握手の失敗では proxy を止まったとみなさない (proxyHealth の down の説明)。
		cfg := tlsConfig()
		if cfg == nil {
			cfg = &tls.Config{}
		} else {
			cfg = cfg.Clone()
		}
		if cfg.ServerName == "" {
			// net/http と同じく、dial する名前 (IDN は punycode) で確かめる。
			host, _, err := net.SplitHostPort(ep.addr)
			if err != nil {
				_ = conn.Close()
				return nil, err
			}
			cfg.ServerName = host
		}
		cfg.NextProtos = nil
		tc := tls.Client(conn, cfg)
		hctx, cancel := context.WithTimeout(ctx, connectTLSTimeout)
		defer cancel()
		if err := tc.HandshakeContext(hctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return tc, nil
	}
}

// pinnedConnectConn is a connection to a forward proxy that rewrites the
// CONNECT request net/http writes on it: the destination host becomes each of
// the addresses resolve returns, in order, until the proxy answers 200. Other
// requests (a plain http:// request forwarded to the proxy) pass unchanged.
//
// 1 つの IP で proxy が 500 / 502 / 503 / 504 を返したら (proxy がその IP へつなげ
// なかった)、または答えが connectAttemptTimeout のうちに来なければ、proxy へつなぎ
// 直して次の IP を試す (proxy の多くは失敗の応答の後に接続を閉じるため)。どの IP でも通らなければ、最後の応答をそのまま net/http に読ませる (今と
// 同じく、proxy の応答の失敗として返り、別の proxy へは送り直さない)。
type pinnedConnectConn struct {
	// ctx は名前の解決とつなぎ直しに使う。Close と、書き換えの終わり (CONNECT で
	// ない要求なら最初の head を送るとき) で取り消す (net/http が CONNECT の待ちを
	// 打ち切って閉じたら、解決とつなぎ直しも止める)。
	ctx     context.Context
	cancel  context.CancelFunc
	open    proxyOpener
	resolve resolveFunc
	// wait は次の IP が残っている間の、1 つの IP への答えの待ち。
	wait time.Duration

	mu     sync.Mutex
	conn   net.Conn
	closed bool
	// 書き換えが済んだら、以降の読み書きは素通しにする。
	done bool
	// head は書きかけの要求の head。
	head []byte
	// pending は net/http に先に読ませる応答 (CONNECT への proxy の応答)。
	pending []byte
	// deadlines はつなぎ直した接続にも掛け直す。
	readDeadline, writeDeadline time.Time
}

func newPinnedConnectConn(ctx context.Context, conn net.Conn, open proxyOpener, resolve resolveFunc, wait time.Duration) *pinnedConnectConn {
	if wait <= 0 {
		wait = connectAttemptTimeout
	}
	ctx, cancel := context.WithCancel(ctx)
	return &pinnedConnectConn{ctx: ctx, cancel: cancel, conn: conn, open: open, resolve: resolve, wait: wait}
}

func (c *pinnedConnectConn) current() net.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn
}

func (c *pinnedConnectConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.done {
		conn := c.conn
		c.mu.Unlock()
		return conn.Write(p)
	}
	c.head = append(c.head, p...)
	end := bytes.Index(c.head, []byte("\r\n\r\n"))
	if end < 0 {
		if len(c.head) > connectHeadMax {
			c.mu.Unlock()
			return 0, errors.New("safehttp: proxy request head too large")
		}
		c.mu.Unlock()
		return len(p), nil
	}
	head := c.head
	c.head = nil
	c.done = true
	conn := c.conn
	c.mu.Unlock()

	method, target, _ := strings.Cut(string(head[:bytes.IndexByte(head, '\n')+1]), " ")
	if method != http.MethodConnect {
		c.cancel()
		if _, err := conn.Write(head); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	target, _, _ = strings.Cut(target, " ")
	if err := c.connect(head, target); err != nil {
		return 0, err
	}
	return len(p), nil
}

// connect sends head with its destination replaced by each address of target
// in turn, and keeps the proxy's answer for net/http to read.
func (c *pinnedConnectConn) connect(head []byte, target string) error {
	defer c.cancel()
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return fmt.Errorf("safehttp: invalid CONNECT target %q: %w", target, err)
	}
	ips, err := c.resolve(c.ctx, host)
	if err != nil {
		return err
	}
	var answer []byte
	var waitErr, reopenErr error
	for i, ip := range ips {
		more := i < len(ips)-1
		if i > 0 {
			if reopenErr = c.reopen(); reopenErr != nil {
				// つなぎ直せなければ、前の IP への proxy の応答を返す。
				break
			}
		}
		pinned := net.JoinHostPort(ip.IP.String(), port)
		resp, status, err := c.exchange(rewriteConnect(head, target, pinned), more)
		if err != nil {
			// 次の IP が残っている間に答えが来なければ、次へ移る。
			var ne net.Error
			if more && errors.As(err, &ne) && ne.Timeout() && c.ctx.Err() == nil {
				waitErr = err
				continue
			}
			return err
		}
		answer, waitErr = resp, nil
		if !retryOtherAddress(status) {
			break
		}
	}
	if answer == nil {
		// 答えを待ち切れずに次へ移り、その後つなぎ直せなかった。待ち切れなかった
		// ことだけを返すと、proxy に届かなくなったことが見えなくなるので両方返す。
		return errors.Join(waitErr, reopenErr)
	}
	c.mu.Lock()
	c.pending = answer
	c.mu.Unlock()
	return nil
}

// retryOtherAddress reports whether the proxy's answer to CONNECT means that
// it could not reach that address, so the next one is worth trying.
func retryOtherAddress(status int) bool {
	// 500 は、宛先へつなげないときに 500 を返す proxy (tinyproxy) のため。
	switch status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// exchange writes req on the current connection and reads the head of the
// proxy's answer. It returns the raw head and its status code. With bounded,
// the answer is awaited for c.wait (connectAttemptTimeout) at most.
func (c *pinnedConnectConn) exchange(req []byte, bounded bool) ([]byte, int, error) {
	conn := c.current()
	if bounded {
		_ = conn.SetReadDeadline(time.Now().Add(c.wait))
		defer func() {
			c.mu.Lock()
			rd := c.readDeadline
			c.mu.Unlock()
			_ = conn.SetReadDeadline(rd)
		}()
	}
	if _, err := conn.Write(req); err != nil {
		return nil, 0, err
	}
	// proxy は CONNECT の応答の後、こちらが話すまで何も送らない (TLS の握手は
	// client から始まる)。1 byte ずつ読み、応答の head より先を読まない。
	var head []byte
	b := make([]byte, 1)
	// 行の区切りが LF だけの proxy も受け付ける (net/http の ReadResponse と同じ)。
	for !bytes.HasSuffix(head, []byte("\n\r\n")) && !bytes.HasSuffix(head, []byte("\n\n")) {
		if len(head) >= connectHeadMax {
			return nil, 0, errors.New("safehttp: proxy response head too large")
		}
		n, err := conn.Read(b)
		head = append(head, b[:n]...)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return nil, 0, err
		}
	}
	first := head[:bytes.IndexByte(head, '\n')]
	_, rest, _ := strings.Cut(string(first), " ")
	code, _, _ := strings.Cut(rest, " ")
	status, err := strconv.Atoi(strings.TrimSpace(code))
	if err != nil {
		return nil, 0, fmt.Errorf("safehttp: malformed proxy response %q", first)
	}
	return head, status, nil
}

// reopen replaces the connection with a new one to the same proxy.
func (c *pinnedConnectConn) reopen() error {
	conn, err := c.open(c.ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = conn.Close()
		return net.ErrClosed
	}
	old := c.conn
	c.conn = conn
	rd, wd := c.readDeadline, c.writeDeadline
	c.mu.Unlock()
	_ = old.Close()
	if !rd.IsZero() {
		_ = conn.SetReadDeadline(rd)
	}
	if !wd.IsZero() {
		_ = conn.SetWriteDeadline(wd)
	}
	return nil
}

// rewriteConnect replaces target with pinned in the request line and the Host
// header of a CONNECT request head.
func rewriteConnect(head []byte, target, pinned string) []byte {
	lines := strings.Split(string(head), "\r\n")
	for i, line := range lines {
		if i == 0 {
			lines[i] = strings.Replace(line, " "+target+" ", " "+pinned+" ", 1)
			continue
		}
		if name, _, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "Host") {
			lines[i] = "Host: " + pinned
		}
	}
	return []byte(strings.Join(lines, "\r\n"))
}

func (c *pinnedConnectConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		c.mu.Unlock()
		return n, nil
	}
	conn := c.conn
	c.mu.Unlock()
	return conn.Read(p)
}

func (c *pinnedConnectConn) Close() error {
	c.cancel()
	c.mu.Lock()
	c.closed = true
	conn := c.conn
	c.mu.Unlock()
	return conn.Close()
}

func (c *pinnedConnectConn) LocalAddr() net.Addr  { return c.current().LocalAddr() }
func (c *pinnedConnectConn) RemoteAddr() net.Addr { return c.current().RemoteAddr() }

func (c *pinnedConnectConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline, c.writeDeadline = t, t
	conn := c.conn
	c.mu.Unlock()
	return conn.SetDeadline(t)
}

func (c *pinnedConnectConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline = t
	conn := c.conn
	c.mu.Unlock()
	return conn.SetReadDeadline(t)
}

func (c *pinnedConnectConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDeadline = t
	conn := c.conn
	c.mu.Unlock()
	return conn.SetWriteDeadline(t)
}
