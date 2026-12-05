package instance

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeInboundIPTarget struct {
	mu    sync.Mutex
	calls map[string][]repository.FederationInboundIPObservation
	err   error
}

func (f *fakeInboundIPTarget) RecordInboundIPs(host string, obs []repository.FederationInboundIPObservation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string][]repository.FederationInboundIPObservation{}
	}
	f.calls[host] = append(f.calls[host], obs...)
	return f.err
}

// fakeIPLogging reports meta.enableIpLogging, or fails to read it.
type fakeIPLogging struct {
	enabled bool
	err     error
}

func (f *fakeIPLogging) Fetch() (*model.Meta, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &model.Meta{EnableIPLogging: f.enabled}, nil
}

var ipLoggingOn = &fakeIPLogging{enabled: true}

// 同じホストと IP の組は、窓の中で 1 つにまとめて、回数と初めて・最後の時刻を持つ (#4339)。
func TestCapabilityBuffer_CoalescesInboundIPs(t *testing.T) {
	ipTarget := &fakeInboundIPTarget{}
	b := NewCapabilityBuffer(nil, time.Hour)
	b.SetInboundIPTarget(ipTarget, ipLoggingOn)
	base := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	tick := 0
	b.clock = func() time.Time { tick++; return base.Add(time.Duration(tick) * time.Second) }

	b.ObserveInboundIP("a.example", "203.0.113.1")
	b.ObserveInboundIP("a.example", "203.0.113.2")
	b.ObserveInboundIP("a.example", "203.0.113.1")
	b.ObserveInboundIP("b.example", "203.0.113.1")
	b.ObserveInboundIP("", "203.0.113.9")
	b.ObserveInboundIP("c.example", "")
	assert.Empty(t, ipTarget.calls, "flush の前には書かない")
	b.FlushNow()

	byIP := map[string]repository.FederationInboundIPObservation{}
	for _, o := range ipTarget.calls["a.example"] {
		byIP[o.IP] = o
	}
	require.Len(t, byIP, 2)
	assert.Equal(t, int64(2), byIP["203.0.113.1"].Count)
	assert.Equal(t, base.Add(1*time.Second), byIP["203.0.113.1"].FirstSeen)
	assert.Equal(t, base.Add(3*time.Second), byIP["203.0.113.1"].LastSeen)
	assert.Equal(t, int64(1), byIP["203.0.113.2"].Count)
	require.Len(t, ipTarget.calls["b.example"], 1)
	assert.Len(t, ipTarget.calls, 2, "空のホストや空の IP は記録しない")

	b.FlushNow()
	assert.Len(t, ipTarget.calls["a.example"], 2, "2 回目の flush は何も書かない")
}

// 1 つのホストが 1 つの窓で持つ IP の数には上限がある (#4339)。
func TestCapabilityBuffer_CapsInboundIPsPerHost(t *testing.T) {
	ipTarget := &fakeInboundIPTarget{}
	b := NewCapabilityBuffer(nil, time.Hour)
	b.SetInboundIPTarget(ipTarget, ipLoggingOn)
	for i := 0; i < maxInboundIPsPerHostPerFlush+10; i++ {
		b.ObserveInboundIP("many.example", fmt.Sprintf("198.51.100.%d", i))
	}
	// 上限に達した後も、すでに持っている IP は数え続ける。
	b.ObserveInboundIP("many.example", "198.51.100.0")
	b.FlushNow()

	obs := ipTarget.calls["many.example"]
	assert.Len(t, obs, maxInboundIPsPerHostPerFlush)
	for _, o := range obs {
		if o.IP == "198.51.100.0" {
			assert.Equal(t, int64(2), o.Count)
		}
	}
}

// 署名方式の target が無くても、配送元の IP は書く。逆に IP の書き込み先が無ければ、
// 署名方式の観測だけを書く (#4339)。
func TestCapabilityBuffer_InboundIPTargetIsIndependent(t *testing.T) {
	ipTarget := &fakeInboundIPTarget{}
	b := NewCapabilityBuffer(nil, time.Hour)
	b.SetInboundIPTarget(ipTarget, ipLoggingOn)
	b.ObserveInboundIP("a.example", "203.0.113.1")
	b.FlushNow()
	assert.Len(t, ipTarget.calls["a.example"], 1)

	target := &fakeCapabilityTarget{}
	b2 := NewCapabilityBuffer(target, time.Hour)
	b2.ObserveInboundIP("a.example", "203.0.113.1")
	b2.ObserveLDSignature("a.example")
	assert.NotPanics(t, b2.FlushNow)
	assert.Equal(t, []string{"ldSignature"}, target.signals())

	var nilBuf *CapabilityBuffer
	assert.NotPanics(t, func() { nilBuf.ObserveInboundIP("a.example", "203.0.113.1") })
}

// IP の記録 (enableIpLogging) が無効なとき、設定を読めないとき、読み出し元が無いときは
// 溜めない (利用者の IP の記録と同じ設定に従う、#4339)。
func TestCapabilityBuffer_InboundIPFollowsIPLoggingSetting(t *testing.T) {
	for name, logging := range map[string]InboundIPLoggingSource{
		"disabled":   &fakeIPLogging{enabled: false},
		"unreadable": &fakeIPLogging{err: errors.New("db down")},
		"unwired":    nil,
	} {
		ipTarget := &fakeInboundIPTarget{}
		b := NewCapabilityBuffer(nil, time.Hour)
		b.SetInboundIPTarget(ipTarget, logging)
		b.ObserveInboundIP("a.example", "203.0.113.1")
		b.FlushNow()
		assert.Empty(t, ipTarget.calls, name)
	}

	// 有効に切り替えた後の観測は溜める。
	logging := &fakeIPLogging{enabled: false}
	ipTarget := &fakeInboundIPTarget{}
	b := NewCapabilityBuffer(nil, time.Hour)
	b.SetInboundIPTarget(ipTarget, logging)
	b.ObserveInboundIP("a.example", "203.0.113.1")
	logging.enabled = true
	b.ObserveInboundIP("a.example", "203.0.113.2")
	b.FlushNow()
	require.Len(t, ipTarget.calls["a.example"], 1)
	assert.Equal(t, "203.0.113.2", ipTarget.calls["a.example"][0].IP)
}
