package processors

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/queue/driver"
)

type fakeFederationErrorPruner struct {
	called    bool
	gotBefore time.Time
	err       error
}

func (f *fakeFederationErrorPruner) DeleteCreatedBefore(t time.Time) (int64, error) {
	f.called, f.gotBefore = true, t
	return 1, f.err
}

// 連合の失敗の記録は、毎日の掃除が7日で消す (#4419)。
func TestClean_PrunesFederationErrors(t *testing.T) {
	proc := NewCleanProcessor(&fakeUserIPPruner{}, &fakeRolePruner{}, &fakeGamePruner{}, &fakeCleanIDGen{},
		&fakeAntennaDeactivator{}, testAntennaThreshold, &fakePendingPruner{})
	pr := &fakeFederationErrorPruner{}
	proc.SetFederationErrorPruner(pr)

	require.NoError(t, proc.Handle(context.Background(), driver.RawTask{TypeName: "test"}))
	assert.True(t, pr.called, "連合の失敗の記録を消していない")
	assert.WithinDuration(t, time.Now().Add(-7*24*time.Hour), pr.gotBefore, time.Minute)
}

// 消すのに失敗しても、後ろの段を止めない。
func TestClean_FederationErrorPruneFailureIsSwallowed(t *testing.T) {
	pending := &fakePendingPruner{}
	proc := NewCleanProcessor(&fakeUserIPPruner{}, &fakeRolePruner{}, &fakeGamePruner{}, &fakeCleanIDGen{},
		&fakeAntennaDeactivator{}, testAntennaThreshold, pending)
	proc.SetFederationErrorPruner(&fakeFederationErrorPruner{err: errors.New("db down")})

	require.NoError(t, proc.Handle(context.Background(), driver.RawTask{TypeName: "test"}))
	assert.True(t, pending.called, "失敗が後ろの sub-task を止めている")
}

// 保持期間は core/federrlog の値そのもの。
func TestFederationErrorRetentionMatchesCore(t *testing.T) {
	assert.Equal(t, federrlog.Retention, federationErrorRetention)
	assert.Equal(t, 7*24*time.Hour, federationErrorRetention)
}
