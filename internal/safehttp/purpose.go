package safehttp

import (
	"context"
	"net/http"
	"sync/atomic"
)

// Purpose names what an outbound request is for (#4303). The set is closed:
// a value outside it is counted as PurposeOther.
type Purpose string

const (
	// PurposeDeliver is an ActivityPub delivery to a remote inbox.
	PurposeDeliver Purpose = "deliver"
	// PurposeFetch is a read from a remote server of the federation: an
	// ActivityPub object or actor, WebFinger, nodeinfo, the Misskey API of a
	// remote server (the stats of a remote user, the metadata of a remote
	// emoji) and the plugin peer protocol. The connectivity diagnosis of a
	// remote host also reads nodeinfo and WebFinger, but counts as
	// PurposeOther.
	PurposeFetch Purpose = "fetch"
	// PurposeMedia is a fetch of remote media: the media proxy, the probe of
	// a remote attachment, the copy of a remote emoji's image and the URL
	// upload of the drive.
	PurposeMedia Purpose = "media"
	// PurposeOther is every other counted request (webhooks, Web Push,
	// captcha, translation, the NSFW detector, URL previews, the export of
	// the local emojis, the connectivity diagnosis of a remote host, the
	// plugins' client, ...) and a request with no purpose.
	//
	// The server counts the requests sent through the outbound clients built
	// in internal/server (outboundClient, outboundRoundTripperFor and the
	// plugin, diagnosis and OAuth clients), wherever they go. Paths that use
	// a client or transport of their own are not counted: the self-check of
	// the server, the summaly proxy, the video thumbnail generator, object
	// storage, the search engine and error reporting.
	PurposeOther Purpose = "other"
)

// Purposes lists every Purpose in a fixed order.
var Purposes = [...]Purpose{PurposeDeliver, PurposeFetch, PurposeMedia, PurposeOther}

func (p Purpose) index() int {
	for i, q := range Purposes {
		if p == q {
			return i
		}
	}
	return len(Purposes) - 1
}

type purposeKey struct{}

// WithPurpose returns ctx carrying p as the purpose of the requests made with
// it.
func WithPurpose(ctx context.Context, p Purpose) context.Context {
	return context.WithValue(ctx, purposeKey{}, p)
}

// PurposeOf returns the purpose ctx carries, or PurposeOther when it carries
// none or one outside the set.
func PurposeOf(ctx context.Context) Purpose {
	p, ok := ctx.Value(purposeKey{}).(Purpose)
	if !ok {
		return PurposeOther
	}
	return Purposes[p.index()]
}

// TagPurpose returns rt wrapped so that a request whose context carries no
// purpose is sent with p. A purpose the caller put on the context is kept.
//
// 用途は http.Client ごとに決める。ActivityPub の client のメソッドは ctx を
// 取らないので、呼び出し側の ctx に印を付ける形では配送と取得を分けられない。
// ctx に載せて下へ渡すのは、下の層 (数える層、#4304 の経路の選び方) が同じ
// 印を読むため。
func TagPurpose(rt http.RoundTripper, p Purpose) http.RoundTripper {
	return &purposeTagger{next: rt, purpose: p}
}

type purposeTagger struct {
	next    http.RoundTripper
	purpose Purpose
}

func (t *purposeTagger) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, ok := req.Context().Value(purposeKey{}).(Purpose); !ok {
		req = req.WithContext(WithPurpose(req.Context(), t.purpose))
	}
	return t.next.RoundTrip(req)
}

// Unwrap returns the wrapped RoundTripper.
func (t *purposeTagger) Unwrap() http.RoundTripper { return t.next }

// Result is how an outbound request ended, as RequestCounter counts it.
type Result string

const (
	// ResultResponse is a request that got a response, whatever its status.
	ResultResponse Result = "response"
	// ResultError is a request whose RoundTrip returned an error: a failure
	// to connect, but also a timeout while waiting for the response.
	ResultError Result = "error"
)

// Results lists every Result in a fixed order.
var Results = [...]Result{ResultResponse, ResultError}

// RequestCounter counts outbound requests by purpose and result (#4303).
// The zero value is ready to use and is safe for concurrent use.
type RequestCounter struct {
	counts [len(Purposes)][len(Results)]atomic.Uint64
	// routes は経路ごとの数 (#4358)。用途と結果の数とは別に、取り出して
	// プロセスの外 (Redis) へ足していく。
	routes routeCounts
}

// RequestCounts is a snapshot of a RequestCounter, indexed like Purposes and
// Results.
type RequestCounts [len(Purposes)][len(Results)]uint64

// Get returns the count of p and r.
func (c RequestCounts) Get(p Purpose, r Result) uint64 {
	ri := 0
	if r == ResultError {
		ri = 1
	}
	return c[p.index()][ri]
}

// Sub returns c minus prev, per purpose and result.
func (c RequestCounts) Sub(prev RequestCounts) RequestCounts {
	var d RequestCounts
	for i := range c {
		for j := range c[i] {
			d[i][j] = c[i][j] - prev[i][j]
		}
	}
	return d
}

// Snapshot returns the counts so far.
func (c *RequestCounter) Snapshot() RequestCounts {
	var s RequestCounts
	for i := range c.counts {
		for j := range c.counts[i] {
			s[i][j] = c.counts[i][j].Load()
		}
	}
	return s
}

// Wrap returns rt wrapped so that every request it sends is counted under the
// purpose its context carries (PurposeOf).
//
// 送り直し (ProxyFailover) の外側に重ねる。プロキシを替えて送り直しても、
// 宛先への要求としては 1 件だから。リダイレクトは http.Client が hop ごとに
// RoundTrip を呼ぶので、hop ごとに 1 件になる。
func (c *RequestCounter) Wrap(rt http.RoundTripper) http.RoundTripper {
	return &countingTransport{next: rt, counter: c}
}

type countingTransport struct {
	next    http.RoundTripper
	counter *RequestCounter
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, trace := withRouteTrace(req.Context())
	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	ri := 0
	if err != nil {
		ri = 1
	}
	p := PurposeOf(req.Context())
	t.counter.counts[p.index()][ri].Add(1)
	t.counter.routes.add(trace.list(), p, err != nil)
	return resp, err
}

// Unwrap returns the wrapped RoundTripper.
func (t *countingTransport) Unwrap() http.RoundTripper { return t.next }
