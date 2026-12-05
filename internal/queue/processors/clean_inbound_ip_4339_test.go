package processors

import (
	"context"
	"errors"
	"testing"
	"time"

	coreinstance "github.com/elythia-network/elythia/internal/core/instance"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeInboundIPPruner struct {
	called    bool
	gotBefore time.Time
	err       error
}

func (f *fakeInboundIPPruner) DeleteLastSeenBefore(t time.Time) (int64, error) {
	f.called, f.gotBefore = true, t
	return 1, f.err
}

// 連合の配送元の IP は、最後に見てから 90 日で消す (#4339)。
func TestClean_PrunesFederationInboundIPs(t *testing.T) {
	proc := NewCleanProcessor(&fakeUserIPPruner{}, &fakeRolePruner{}, &fakeGamePruner{}, &fakeCleanIDGen{},
		&fakeAntennaDeactivator{}, testAntennaThreshold, &fakePendingPruner{})
	pr := &fakeInboundIPPruner{}
	proc.SetFederationInboundIPPruner(pr)

	require.NoError(t, proc.Handle(context.Background(), driver.RawTask{TypeName: "test"}))
	assert.True(t, pr.called, "配送元の IP を消していない")
	assert.WithinDuration(t, time.Now().Add(-90*24*time.Hour), pr.gotBefore, time.Minute)
}

// 消すのに失敗しても、後ろの段を止めない。
func TestClean_FederationInboundIPPruneFailureIsSwallowed(t *testing.T) {
	pending := &fakePendingPruner{}
	proc := NewCleanProcessor(&fakeUserIPPruner{}, &fakeRolePruner{}, &fakeGamePruner{}, &fakeCleanIDGen{},
		&fakeAntennaDeactivator{}, testAntennaThreshold, pending)
	proc.SetFederationInboundIPPruner(&fakeInboundIPPruner{err: errors.New("db down")})

	require.NoError(t, proc.Handle(context.Background(), driver.RawTask{TypeName: "test"}))
	assert.True(t, pending.called, "失敗が後ろの sub-task を止めている")
}

// 保持期間は core/instance の値そのもの。
func TestFederationInboundIPRetentionMatchesCore(t *testing.T) {
	assert.Equal(t, coreinstance.InboundIPRetention, federationInboundIPRetention)
	assert.Equal(t, 90*24*time.Hour, federationInboundIPRetention)
}
