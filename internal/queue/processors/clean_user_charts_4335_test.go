package processors

import (
	"context"
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeUserChartPurger struct {
	called bool
	ctx    context.Context
	n      int64
	err    error
}

func (f *fakeUserChartPurger) PurgeDeletedUserCharts(ctx context.Context) (int64, error) {
	f.called, f.ctx = true, ctx
	return f.n, f.err
}

// 毎日の掃除で、消した利用者の利用者別のチャートの行を消す (#4335)。
func TestClean_PurgesDeletedUserCharts(t *testing.T) {
	proc := NewCleanProcessor(&fakeUserIPPruner{}, &fakeRolePruner{}, &fakeGamePruner{}, &fakeCleanIDGen{},
		&fakeAntennaDeactivator{}, testAntennaThreshold, &fakePendingPruner{})
	pr := &fakeUserChartPurger{n: 3}
	proc.SetDeletedUserChartPurger(pr)

	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "job")
	require.NoError(t, proc.Handle(ctx, driver.RawTask{TypeName: "test"}))
	assert.True(t, pr.called, "消した利用者のチャートの行を消していない")
	require.NotNil(t, pr.ctx)
	assert.Equal(t, "job", pr.ctx.Value(ctxKey{}), "ジョブの ctx を渡していない (止めるときに文を取り消せない)")
}

// 消すのに失敗しても、ジョブは成功扱いで、後ろの sub-task を止めない。見るのは
// チャートの掃除より後に走る段 (pending と antenna)。
func TestClean_DeletedUserChartPurgeFailureIsSwallowed(t *testing.T) {
	pending := &fakePendingPruner{}
	antenna := &fakeAntennaDeactivator{}
	proc := NewCleanProcessor(&fakeUserIPPruner{}, &fakeRolePruner{}, &fakeGamePruner{}, &fakeCleanIDGen{},
		antenna, testAntennaThreshold, pending)
	proc.SetDeletedUserChartPurger(&fakeUserChartPurger{n: 1, err: errors.New("db down")})

	require.NoError(t, proc.Handle(context.Background(), driver.RawTask{TypeName: "test"}))
	assert.True(t, pending.called, "失敗が後ろの sub-task (pending) を止めている")
	assert.True(t, antenna.called, "失敗が後ろの sub-task (antenna) を止めている")
}
