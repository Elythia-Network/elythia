// Package main is a minimal HTTP black-hole receiver used by the queue
// bench (#563) and the mixed endpoint set of tests/bench/ab (#4455) to absorb
// deliver/inbox POST traffic without doing any work. Every request outside
// the control endpoints (/healthz, /stats, /reset, /nth) returns 204 No Content
// immediately so the sender's queue can drain at its native throughput. Only
// POSTs are counted (#4455).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

func main() {
	runAndExit(os.Args[1:], func(server *http.Server) error {
		return server.ListenAndServe()
	}, log.Fatalf)
}

// run parses the flags and starts the server. listen is injectable so the
// startup can be tested without binding a port (the same shape as
// tests/bench/queue/deliveryreceiver).
func run(args []string, listen func(*http.Server) error) error {
	flags := flag.NewFlagSet("blackhole", flag.ContinueOnError)
	addr := flags.String("addr", ":8080", "listen address")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse flags: %w", err)
	}
	log.Printf("blackhole listening on %s", *addr)
	return listen(&http.Server{Addr: *addr, Handler: newSink(time.Now).handler()})
}

func runAndExit(args []string, listen func(*http.Server) error, fatalf func(string, ...any)) {
	if err := run(args, listen); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatalf("serve: %v", err)
	}
}

// sink records when each POST arrived since the last reset.
//
// 届いた時刻を受け口の側で残すのは、tests/bench/ab の mixed (#4455) が「負荷の終わりから、
// N 件目の配送が届くまで」を測るため。数を外から読んで時刻を付けると、読む側の手間
// (docker compose exec など、1 回で数百 ms) が時刻の粒度になる
type sink struct {
	now func() time.Time

	mu       sync.Mutex
	arrivals []int64 // Unix nanoseconds
}

func newSink(now func() time.Time) *sink {
	return &sink{now: now}
}

func (s *sink) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// 数えるのは配送 (POST) だけ。送る側がこの受け口に GET (nodeinfo やアクターの取得) を
		// 出すと、それを配送に数えて期待した数に早く届き、捌けるまでの時間が短く出る
		if r.Method == http.MethodPost {
			at := s.now().UnixNano()
			s.mu.Lock()
			s.arrivals = append(s.arrivals, at)
			s.mu.Unlock()
		}
		// body をドレインしないと keep-alive で次の req と混ざる場合があるため
		// io.Discard 相当の処理を入れる。Misskey TS / mk-go の deliver client
		// は keep-alive を有効にしてくる前提。
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		n := len(s.arrivals)
		s.mu.Unlock()
		_, _ = w.Write(fmt.Appendf(nil, `{"hits":%d}`, n))
	})
	mux.HandleFunc("/reset", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.arrivals = nil
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// /nth?n=N returns when the N-th POST since the last reset arrived, in
	// Unix nanoseconds. 404 until N POSTs have arrived.
	mux.HandleFunc("/nth", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.URL.Query().Get("n"))
		if err != nil || n < 1 {
			http.Error(w, "n must be a positive integer", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		var at int64
		ok := n <= len(s.arrivals)
		if ok {
			at = s.arrivals[n-1]
		}
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(fmt.Appendf(nil, `{"at":%d}`, at))
	})
	return mux
}
