package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/elythia-network/elythia/internal/safehttp"
)

// outboundRequestLogInterval is how often runOutboundRequestLog logs the
// outbound requests of the interval (#4303).
const outboundRequestLogInterval = time.Hour

// outboundRequestsDesc describes mk_outbound_requests_total.
var outboundRequestsDesc = prometheus.NewDesc(
	"mk_outbound_requests_total",
	"Outbound HTTP requests by purpose (deliver, fetch, media, other) and result (response, error).",
	[]string{"purpose", "result"}, nil,
)

// outboundRequestCollector exposes a safehttp.RequestCounter as
// mk_outbound_requests_total (#4303).
type outboundRequestCollector struct {
	counter *safehttp.RequestCounter
}

func newOutboundRequestCollector(c *safehttp.RequestCounter) prometheus.Collector {
	return outboundRequestCollector{counter: c}
}

func (c outboundRequestCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- outboundRequestsDesc
}

func (c outboundRequestCollector) Collect(ch chan<- prometheus.Metric) {
	snap := c.counter.Snapshot()
	for _, p := range safehttp.Purposes {
		for _, r := range safehttp.Results {
			ch <- prometheus.MustNewConstMetric(outboundRequestsDesc, prometheus.CounterValue,
				float64(snap.Get(p, r)), string(p), string(r))
		}
	}
}

// outboundRequestLog logs the outbound requests by purpose, one line per
// window (#4303).
//
// /metrics を有効にしていない構成 (既定) でも件数を読めるよう、ログにも出す
// (#4303)。中継 Worker の無料枠 (1 日 10 万) に載せられる用途を、この行を
// 1 日分足して決める。
type outboundRequestLog struct {
	counter *safehttp.RequestCounter
	prev    safehttp.RequestCounts
	since   time.Time
}

// newOutboundRequestLog starts the first window now: the requests counted
// before it are not logged.
func newOutboundRequestLog(counter *safehttp.RequestCounter) *outboundRequestLog {
	return &outboundRequestLog{counter: counter, prev: counter.Snapshot(), since: time.Now()}
}

// run logs, every interval, the requests of the interval, until ctx is done.
// When ctx is done it logs the requests since the last line. Nothing is
// logged for a window without requests.
//
// 止めるときの最後の行は、この部品を止めた時点までの数で、その後に終わった要求
// (止める途中で終わった配送など) は入らない。/metrics の数には入る。
func (l *outboundRequestLog) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.logWindow()
			return
		case <-ticker.C:
			l.logWindow()
		}
	}
}

func (l *outboundRequestLog) logWindow() {
	now := time.Now()
	cur := l.counter.Snapshot()
	logOutboundRequests(cur.Sub(l.prev), now.Sub(l.since))
	l.prev, l.since = cur, now
}

// logOutboundRequests logs one line with the counts d of a window of length
// window, or nothing when d is all zero.
func logOutboundRequests(d safehttp.RequestCounts, window time.Duration) {
	var total uint64
	attrs := make([]any, 0, 2+4*len(safehttp.Purposes))
	attrs = append(attrs, "window", window.Round(time.Second).String())
	for _, p := range safehttp.Purposes {
		resp, errs := d.Get(p, safehttp.ResultResponse), d.Get(p, safehttp.ResultError)
		total += resp + errs
		attrs = append(attrs, string(p), resp+errs, string(p)+"_errors", errs)
	}
	if total == 0 {
		return
	}
	slog.Info("outbound: requests by purpose", attrs...)
}
