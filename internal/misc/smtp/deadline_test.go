package smtp

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// silentSMTP accepts one connection, hands it to serve, and then keeps it open
// without answering until the client closes it. closed is closed at that point.
func silentSMTP(t *testing.T, serve func(net.Conn)) (port int, closed <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	done := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
		_, _ = bufio.NewReader(conn).WriteTo(discard{})
		close(done)
	}()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ = strconv.Atoi(p)
	return port, done
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// A server that stops answering does not keep the sender and its connection.
func TestSendMessage_GivesUpOnSilentServer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		secure bool
		serve  func(net.Conn)
	}{
		{"no greeting", false, func(net.Conn) {}},
		{"silent after EHLO", false, func(conn net.Conn) {
			fmt.Fprint(conn, "220 localhost ESMTP\r\n")
			r := bufio.NewReader(conn)
			for {
				line, err := r.ReadString('\n')
				if err != nil || strings.HasPrefix(line, "MAIL") {
					return
				}
				fmt.Fprint(conn, "250 localhost\r\n")
			}
		}},
		{"no TLS handshake", true, func(net.Conn) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port, closed := silentSMTP(t, tc.serve)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				SendMessage("127.0.0.1", port, nil, nil, "from@example.com", "to@example.com",
					Message{Subject: "s", Text: "b"}, Options{Secure: tc.secure, DialogTimeout: 200 * time.Millisecond})
			}()
			for _, ch := range []<-chan struct{}{returned, closed} {
				select {
				case <-ch:
				case <-time.After(5 * time.Second):
					t.Fatal("the sender still waits for the server")
				}
			}
		})
	}
}

// The deadline stays after the implicit TLS handshake.
func TestSendMessage_KeepsDeadlineAfterTLSHandshake(t *testing.T) {
	// SendMessage は証明書を検証するので、自己署名のサーバーとは握手できない。
	// 握手の後の期限は secureConn で確かめる。
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.StartTLS()
	defer srv.Close()
	client, server := net.Pipe()
	defer server.Close()
	go func() { _ = tls.Server(server, &tls.Config{Certificates: srv.TLS.Certificates}).Handshake() }()

	rec := &deadlineConn{Conn: client}
	want := time.Now().Add(time.Minute)
	conn, err := secureConn(rec, &tls.Config{InsecureSkipVerify: true}, want)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	defer conn.Close()
	if got := rec.last; !got.Equal(want) {
		t.Errorf("deadline after the handshake = %v, want %v", got, want)
	}
}

// deadlineConn records the last deadline set on it.
type deadlineConn struct {
	net.Conn
	last time.Time
}

func (c *deadlineConn) SetDeadline(t time.Time) error {
	c.last = t
	return c.Conn.SetDeadline(t)
}
