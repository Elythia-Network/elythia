package federrlog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

type fakeTarget struct {
	mu     sync.Mutex
	writes [][]model.FederationError
	err    error
}

func (f *fakeTarget) InsertFederationErrors(rows []model.FederationError) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, rows)
	return f.err
}

func (f *fakeTarget) all() []model.FederationError {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.FederationError
	for _, w := range f.writes {
		out = append(out, w...)
	}
	return out
}

type seqIDGen struct {
	mu sync.Mutex
	n  int
}

func (g *seqIDGen) Generate(t time.Time) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return fmt.Sprintf("%d-%d", t.Unix(), g.n)
}

func newTestBuffer(t *testing.T) (*Buffer, *fakeTarget, *time.Time) {
	t.Helper()
	target := &fakeTarget{}
	b := NewBuffer(target, &seqIDGen{}, time.Hour)
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	b.clock = func() time.Time { return now }
	return b, target, &now
}

// 同じ相手・同じ理由の失敗は、窓の中で1行にまとめて件数を数える (#4419)。
func TestBuffer_CoalescesSameKey(t *testing.T) {
	b, target, now := newTestBuffer(t)
	t0 := *now
	b.Record(Entry{Direction: DirectionInbound, Host: "Remote.Example", ActorURI: "https://remote.example/users/a",
		Reason: ReasonSignatureInvalid, ActivityType: "Follow", Err: errors.New("first")})
	*now = t0.Add(30 * time.Second)
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example", ActorURI: "https://remote.example/users/a",
		Reason: ReasonSignatureInvalid, ActivityType: "Create", Err: errors.New("second")})
	// 理由・向き・actor・こちらの利用者のどれかが違えば別の行。
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example", ActorURI: "https://remote.example/users/a", Reason: ReasonKeyNotFound})
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", ActorURI: "https://remote.example/users/a", Reason: ReasonSignatureInvalid})
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example", ActorURI: "https://remote.example/users/b", Reason: ReasonSignatureInvalid})
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example", ActorURI: "https://remote.example/users/a", LocalUserID: "u1", Reason: ReasonSignatureInvalid})
	b.FlushNow()

	rows := target.all()
	require.Len(t, rows, 5)
	var merged *model.FederationError
	for i := range rows {
		r := &rows[i]
		if r.Reason == ReasonSignatureInvalid && r.Direction == DirectionInbound && r.LocalUserID == nil &&
			r.ActorURI != nil && *r.ActorURI == "https://remote.example/users/a" {
			merged = r
		}
	}
	require.NotNil(t, merged)
	assert.Equal(t, int64(2), merged.Count)
	assert.Equal(t, "remote.example", merged.Host, "ホストは小文字で残す")
	assert.True(t, merged.CreatedAt.Equal(t0), "初めて起きた時刻")
	assert.True(t, merged.LastSeenAt.Equal(t0.Add(30*time.Second)), "最後に起きた時刻")
	assert.Equal(t, "Create", *merged.ActivityType, "最後の activity を残す")
	assert.Equal(t, "second", merged.Message)
	assert.NotEmpty(t, merged.ID)

	// 次の窓は新しい行にする。
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example", ActorURI: "https://remote.example/users/a", Reason: ReasonSignatureInvalid})
	b.FlushNow()
	require.Len(t, target.writes, 2)
	require.Len(t, target.writes[1], 1)
	assert.Equal(t, int64(1), target.writes[1][0].Count)
	// 空の窓は書かない。
	b.FlushNow()
	assert.Len(t, target.writes, 2)
}

// 向き・ホスト・理由が無いものは記録しない。列に入らない値は捨てる (切らない)。
func TestBuffer_IgnoresAndFits(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	b.Record(Entry{Host: "remote.example", Reason: ReasonTimeout})
	b.Record(Entry{Direction: DirectionOutbound, Reason: ReasonTimeout})
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example"})
	b.Record(Entry{Direction: DirectionOutbound, Host: strings.Repeat("a", 129), Reason: ReasonTimeout})
	b.FlushNow()
	assert.Empty(t, target.writes)

	long := "https://remote.example/" + strings.Repeat("x", 600)
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", ActorURI: long, ActivityID: long,
		LocalUserID: strings.Repeat("u", 33), ActivityType: "Create\x00", HTTPStatus: 503, Reason: ReasonServerError,
		Err: errors.New(strings.Repeat("e", 400))})
	b.FlushNow()
	rows := target.all()
	require.Len(t, rows, 1)
	assert.Nil(t, rows[0].ActorURI, "長すぎる URI は切らずに捨てる")
	assert.Nil(t, rows[0].ActivityID)
	assert.Nil(t, rows[0].LocalUserID)
	assert.Nil(t, rows[0].ActivityType, "列に入らない値は捨てる")
	require.NotNil(t, rows[0].HTTPStatus)
	assert.Equal(t, 503, *rows[0].HTTPStatus)
	assert.Equal(t, 256, len([]rune(rows[0].Message)), "文は列の長さで切る")
}

// 窓の中の鍵の数には上限がある。上限を超えた新しい鍵は捨て、既にある鍵は数え続ける。
// 確かめた失敗と確かめていない失敗は、別の枠で数える (#4419)。
func TestBuffer_Limits(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	for i := range MaxPendingOutgoing {
		b.Record(Entry{Direction: DirectionOutbound, Host: fmt.Sprintf("h%d.example", i), Reason: ReasonTimeout, Verified: true})
	}
	b.Record(Entry{Direction: DirectionOutbound, Host: "over.example", Reason: ReasonTimeout, Verified: true})
	b.Record(Entry{Direction: DirectionOutbound, Host: "h0.example", Reason: ReasonTimeout, Verified: true})
	assert.Equal(t, 1, b.dropped)
	b.FlushNow()
	rows := target.all()
	require.Len(t, rows, MaxPendingOutgoing)
	for _, r := range rows {
		assert.NotEqual(t, "over.example", r.Host)
		if r.Host == "h0.example" {
			assert.Equal(t, int64(2), r.Count)
		}
	}
	assert.Zero(t, b.dropped, "数えた分は flush で戻す")
	// 次の窓では、また記録する。
	b.Record(Entry{Direction: DirectionOutbound, Host: "over.example", Reason: ReasonTimeout, Verified: true})
	b.FlushNow()
	assert.Equal(t, "over.example", target.writes[len(target.writes)-1][0].Host)
}

// 確かめていない受信の失敗で枠を埋められても、確かめた受信・送信・鍵の取得の記録は
// 落とさない (#4419)。
func TestBuffer_UnverifiedFloodDoesNotStarveVerified(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	for i := range MaxPendingInboundUnverified + 50 {
		b.Record(Entry{Direction: DirectionInbound, Host: fmt.Sprintf("flood%d.example", i), Reason: ReasonDateSkew})
	}
	b.Record(Entry{Direction: DirectionOutbound, Host: "real.example", Reason: ReasonServerError, Verified: true})
	b.Record(Entry{Direction: DirectionKeyFetch, Host: "real.example", Reason: ReasonKeyFetchFailed, Verified: true})
	b.Record(Entry{Direction: DirectionInbound, Host: "real.example", Reason: ReasonProcessingFailed, Verified: true})
	assert.Equal(t, 50, b.dropped)
	b.FlushNow()
	rows := target.all()
	unverified, verified := 0, 0
	for _, r := range rows {
		if r.Verified {
			verified++
		} else {
			unverified++
		}
	}
	assert.Equal(t, MaxPendingInboundUnverified, unverified)
	assert.Equal(t, 3, verified, "確かめた記録は落とさない")
}

// 受信の失敗で、同じ (ホスト, 理由, 確かめたか) の actor・利用者の組は上限までで、
// 超えた分はホストだけの行にまとめる。確かめた受信にも掛ける (自分の鍵を持つ相手が
// 宛先や actor を変えて送れるため)。送信には掛けない。
func TestBuffer_InboundActorsPerHostCollapse(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	for _, verified := range []bool{false, true} {
		for i := range MaxInboundActorsPerHost + 5 {
			b.Record(Entry{Direction: DirectionInbound, Host: "spoofed.example", Verified: verified,
				ActorURI: fmt.Sprintf("https://spoofed.example/users/u%d", i), LocalUserID: "bob", Reason: ReasonDateSkew})
		}
		// 既に持っている actor は上限の後も数え続ける。
		b.Record(Entry{Direction: DirectionInbound, Host: "spoofed.example", Verified: verified,
			ActorURI: "https://spoofed.example/users/u0", LocalUserID: "bob", Reason: ReasonDateSkew})
	}
	// 別の理由は別に数える。
	b.Record(Entry{Direction: DirectionInbound, Host: "spoofed.example", ActorURI: "https://spoofed.example/users/x", Reason: ReasonDigestMismatch})
	for i := range MaxInboundActorsPerHost + 5 {
		b.Record(Entry{Direction: DirectionOutbound, Host: "out.example",
			LocalUserID: fmt.Sprintf("u%d", i), Reason: ReasonServerError, Verified: true})
	}
	assert.Zero(t, b.dropped)
	b.FlushNow()
	perActor := map[bool]int{}
	collapsed := map[bool]int64{}
	outbound := 0
	for _, r := range target.all() {
		switch {
		case r.Direction == DirectionOutbound:
			outbound++
		case r.Reason == ReasonDigestMismatch:
			assert.NotNil(t, r.ActorURI)
		case r.ActorURI == nil:
			assert.Nil(t, r.LocalUserID, "まとめた行は利用者も持たない")
			collapsed[r.Verified] = r.Count
		default:
			perActor[r.Verified]++
			if *r.ActorURI == "https://spoofed.example/users/u0" {
				assert.Equal(t, int64(2), r.Count)
			}
		}
	}
	for _, verified := range []bool{false, true} {
		assert.Equal(t, MaxInboundActorsPerHost, perActor[verified], "verified=%v", verified)
		assert.Equal(t, int64(5), collapsed[verified], "超えた分は 1 行にまとめて数える (verified=%v)", verified)
	}
	assert.Equal(t, MaxInboundActorsPerHost+5, outbound, "送信はまとめない")
}

// 確かめた受信で枠を埋められても、送信・鍵の取得の記録は落とさない。
func TestBuffer_VerifiedInboundDoesNotStarveOutgoing(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	for i := range MaxPendingInboundVerified + 50 {
		b.Record(Entry{Direction: DirectionInbound, Host: fmt.Sprintf("signed%d.example", i), Reason: ReasonActorMismatch, Verified: true})
	}
	b.Record(Entry{Direction: DirectionOutbound, Host: "real.example", Reason: ReasonServerError, Verified: true})
	b.Record(Entry{Direction: DirectionKeyFetch, Host: "real.example", Reason: ReasonKeyFetchFailed, Verified: true})
	assert.Equal(t, 50, b.dropped)
	b.FlushNow()
	inbound, other := 0, 0
	for _, r := range target.all() {
		if r.Direction == DirectionInbound {
			inbound++
		} else {
			other++
		}
	}
	assert.Equal(t, MaxPendingInboundVerified, inbound)
	assert.Equal(t, 2, other)
}

// DB が落ちていてまとめた書き込みが失敗したときは、1 行ずつの書き直しを続けて
// 3 回落ちたところで諦める。
func TestBuffer_RowFallbackGivesUpOnRepeatedFailures(t *testing.T) {
	target := &fakeTarget{err: errors.New("db down")}
	b := NewBuffer(target, &seqIDGen{}, time.Hour)
	for i := range 20 {
		b.Record(Entry{Direction: DirectionOutbound, Host: fmt.Sprintf("h%d.example", i), Reason: ReasonTimeout, Verified: true})
	}
	b.FlushNow()
	assert.Len(t, target.writes, 1+maxConsecutiveRowFailures)
}

// 確かめたかどうかは鍵に入る (同じ相手でも、確かめた行と確かめていない行を混ぜない)。
// 確かめていないホストが IP のものは残さない。ホストの末尾のドットは外す。
func TestBuffer_VerifiedKeyAndHosts(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example.", ActorURI: "https://remote.example/users/a", Reason: ReasonSignatureInvalid})
	b.Record(Entry{Direction: DirectionInbound, Host: "remote.example", ActorURI: "https://remote.example/users/a", Reason: ReasonSignatureInvalid, Verified: true})
	b.Record(Entry{Direction: DirectionInbound, Host: "192.0.2.1", Reason: ReasonDateSkew})
	b.Record(Entry{Direction: DirectionInbound, Host: "[2001:db8::1]:8443", Reason: ReasonDateSkew})
	b.Record(Entry{Direction: DirectionOutbound, Host: "192.0.2.2:8443", Reason: ReasonTimeout, Verified: true})
	b.Record(Entry{Direction: DirectionInbound, Host: "bad\x00.example", Reason: ReasonDateSkew})
	b.FlushNow()
	rows := target.all()
	require.Len(t, rows, 3)
	hosts := map[string]bool{}
	verified := 0
	for _, r := range rows {
		hosts[r.Host] = true
		if r.Verified {
			verified++
		}
	}
	assert.Equal(t, map[string]bool{"remote.example": true, "192.0.2.2:8443": true}, hosts)
	assert.Equal(t, 2, verified)
}

// 1 行が書けなくても、同じ窓のほかの行は 1 行ずつ書き直して残す。
func TestBuffer_BatchFailureFallsBackToRows(t *testing.T) {
	target := &rowFailingTarget{}
	b := NewBuffer(target, &seqIDGen{}, time.Hour)
	b.Record(Entry{Direction: DirectionOutbound, Host: "a.example", Reason: ReasonTimeout, Verified: true})
	b.Record(Entry{Direction: DirectionOutbound, Host: "bad.example", Reason: ReasonTimeout, Verified: true})
	b.Record(Entry{Direction: DirectionOutbound, Host: "c.example", Reason: ReasonTimeout, Verified: true})
	b.FlushNow()
	assert.ElementsMatch(t, []string{"a.example", "c.example"}, target.written)
}

// rowFailingTarget fails any write that contains bad.example.
type rowFailingTarget struct{ written []string }

func (f *rowFailingTarget) InsertFederationErrors(rows []model.FederationError) error {
	for _, r := range rows {
		if r.Host == "bad.example" {
			return errors.New("bad row")
		}
	}
	for _, r := range rows {
		f.written = append(f.written, r.Host)
	}
	return nil
}

// 同時に閉じても panic しない。
func TestBuffer_ConcurrentClose(t *testing.T) {
	b := NewBuffer(&fakeTarget{}, &seqIDGen{}, time.Hour)
	b.Start(context.Background())
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.Close()
		}()
	}
	wg.Wait()
}

// 書き込みに失敗しても止まらず、失敗した行は積み直さない (メモリを膨らませない)。
func TestBuffer_WriteFailureIsDropped(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	target.err = errors.New("db down")
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonTimeout})
	b.FlushNow()
	require.Len(t, target.writes, 2, "まとめた書き込みと、1 行ずつの書き直し")
	target.err = nil
	b.FlushNow()
	assert.Len(t, target.writes, 2, "失敗した行を次の窓で書き直さない")
}

// 閉じるときに残りを書き、閉じた後の記録は捨てる。
func TestBuffer_CloseFlushesAndStopsRecording(t *testing.T) {
	b, target, _ := newTestBuffer(t)
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonTimeout})
	b.Close()
	require.Len(t, target.all(), 1)
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonTimeout})
	b.FlushNow()
	assert.Len(t, target.all(), 1)

	var nilBuf *Buffer
	nilBuf.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonTimeout})
}

// Start した後は、間隔ごとに書き、Close で残りを書いて止まる。
func TestBuffer_StartFlushesPeriodically(t *testing.T) {
	target := &fakeTarget{}
	b := NewBuffer(target, &seqIDGen{}, 10*time.Millisecond)
	b.Start(context.Background())
	b.Start(context.Background())
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonTimeout})
	require.Eventually(t, func() bool { return len(target.all()) == 1 }, 5*time.Second, 5*time.Millisecond)
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonServerError})
	b.Close()
	b.Close()
	assert.Len(t, target.all(), 2, "Close が残りを書く")
}

// ctx が終わったときも残りを書いて止まる。
func TestBuffer_ContextCancelFlushes(t *testing.T) {
	target := &fakeTarget{}
	b := NewBuffer(target, &seqIDGen{}, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	b.Start(ctx)
	b.Record(Entry{Direction: DirectionOutbound, Host: "remote.example", Reason: ReasonTimeout})
	cancel()
	<-b.doneCh
	assert.Len(t, target.all(), 1)
	assert.Equal(t, time.Minute, NewBuffer(target, &seqIDGen{}, 0).flushIn, "0 以下は1分")
}

// 文に入った IP を消す。IP でない数字や16進の語は残す。
func TestScrubIPs(t *testing.T) {
	cases := map[string]string{
		`Post "https://remote.example/inbox": dial tcp 192.0.2.1:443: connect: connection refused`: `Post "https://remote.example/inbox": dial tcp [ip]:443: connect: connection refused`,
		`addr:192.0.2.1`:                          `addr:[ip]`,
		`cafe.192.0.2.1`:                          `cafe.[ip]`,
		`192.0.2.1abc`:                            `[ip]abc`,
		`addr:2001:db8::1 refused`:                `addr:[ip] refused`,
		`peer ::ffff:192.0.2.3 refused`:           `peer [ip]:[ip] refused`,
		`remote fe80::1.`:                         `remote [ip].`,
		`not an ip 999.0.2.1`:                     `not an ip 999.0.2.1`,
		`dial tcp [2001:db8::1]:443: i/o timeout`: `dial tcp [[ip]]:443: i/o timeout`,
		`x509: certificate is valid for 198.51.100.7, not remote.example`: `x509: certificate is valid for [ip], not remote.example`,
		`refusing private address 10.0.0.1.`:                              `refusing private address [ip].`,
		`server error: 503 Service Unavailable`:                           `server error: 503 Service Unavailable`,
		`key deadbeef at 12:34:56 v1.2`:                                   `key deadbeef at 12:34:56 v1.2`,
		``:                                                                ``,
	}
	for in, want := range cases {
		assert.Equal(t, want, ScrubIPs(in), in)
	}
	assert.Equal(t, "", Message(nil))
	assert.Equal(t, "dial [ip]", Message(errors.New("dial 192.0.2.9")))
	assert.Equal(t, "401 Unauthorized  injected  line", Message(errors.New("401 Unauthorized\r\ninjected\x1b line")), "制御文字は空白にする")
}
