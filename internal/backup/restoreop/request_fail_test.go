package restoreop

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failCmd makes every command named name fail until the returned function is
// called.
func (e *env) failCmd(name string) (stop func()) {
	e.interceptCmd(func(cmd redis.Cmder) error {
		if cmd.Name() == name {
			return errors.New("ERR not available")
		}
		return nil
	})
	return func() { e.interceptCmd(nil) }
}

// endedUnchanged waits for opID to end as aborted, with the current database
// in place, the new one dropped and the job slot given back.
func (e *env) endedUnchanged(opID string) {
	e.t.Helper()
	e.waitStep(opID, StepAborted)
	assert.Equal(e.t, map[string]string{testDB: "current", "postgres": "maint"}, e.db.names())
	e.waitMaintenanceGone(5 * time.Second)
	require.Eventually(e.t, func() bool { return !e.slot.isHeld() }, 5*time.Second, 5*time.Millisecond, "the slot is given back")
	cur, err := e.store.Current(context.Background())
	require.NoError(e.t, err)
	assert.Nil(e.t, cur, "another restore can start")
}

// 確定の段を書いた直後に要求が切れても (管理者がページを閉じた、など)、操作は
// 最後まで進む (#4575)。
func TestConfirm_RequestCancelledAfterTheStep(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	rec, _ := e.prepare()
	reached, release := e.pauseAfterStepTo(StepEntering)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- e.m.Confirm(ctx, rec.OpID) }()
	<-reached
	cancel()
	release()
	require.NoError(t, <-result)
	e.waitStep(rec.OpID, StepDone)
	assert.Contains(t, e.db.content(testDB), "restored:")
}

// 確定の段を書いた後に記録を読めなければ、誤りを返し、入れ替えずに終わらせる (#4575)。
func TestConfirm_RecordUnreadableAfterTheStep(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	rec, _ := e.prepare()
	stop := e.failCmd("hgetall")
	require.Error(t, e.m.Confirm(context.Background(), rec.OpID))
	assert.True(t, e.slot.isHeld(), "the slot is kept until the operation has ended")
	stop()
	e.endedUnchanged(rec.OpID)
}

// 応答が失われて送り直した確定は、行が読めれば書けたと分かるので、そのまま進む。
func TestConfirm_ReplayedStep(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	rec, _ := e.prepare()
	e.replayStepTo(StepEntering)
	require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
	require.True(t, e.replayed())
	e.waitStep(rec.OpID, StepDone)
}

// 書けたかを確かめられないうちに誤りを返した確定は、後で書けていたと分かれば、
// 入れ替えずに終わらせる (#4575)。
func TestConfirm_OutcomeUnknown(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	rec, _ := e.prepare()
	e.replayStepTo(StepEntering)
	stop := e.failCmd("lrange")
	require.Error(t, e.m.Confirm(context.Background(), rec.OpID))
	require.True(t, e.replayed())
	stop()
	e.endedUnchanged(rec.OpID)
}

// 二重の確定は、後の方の結果を確かめられなくても、先の確定が進めている操作を
// 終わらせない。
func TestConfirm_SecondOneDoesNotEndTheFirst(t *testing.T) {
	e := newEnv(t)
	rec, _ := e.prepare()
	// 報告するプロセスがいても、接続が残っている間は held にならない。
	e.db.mu.Lock()
	e.db.conns[testDB] = 1
	e.db.mu.Unlock()
	e.process("p1")
	require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
	stop := e.failCmd("lrange")
	require.ErrorIs(t, e.m.Confirm(context.Background(), rec.OpID), ErrStep)
	stop()
	// 裏で確かめる間隔 (Poll) を何回か待つ。
	time.Sleep(20 * e.opts.Poll)
	assert.Equal(t, StepEntering, e.waitStep(rec.OpID, StepEntering, StepAborted).Step)
	e.db.mu.Lock()
	e.db.conns[testDB] = 0
	e.db.mu.Unlock()
	e.waitStep(rec.OpID, StepDone)
}

// 送っていないと分かる失敗なら、準備のできた操作はそのまま残り、もう一度確定できる。
func TestConfirm_NotWrittenCanBeRetried(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	rec, _ := e.prepare()
	e.m.failStep = newFailOnce(StepEntering).hook
	require.Error(t, e.m.Confirm(context.Background(), rec.OpID))
	require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
	e.waitStep(rec.OpID, StepDone)
}

// 記録の名前がおかしくて運営者に渡すときも、枠を返す。
func TestConfirm_BadRecordGivesTheSlotBack(t *testing.T) {
	e := newEnv(t)
	rec, _ := e.prepare()
	require.NoError(t, e.rdb.HSet(context.Background(), "p:elythia:maintenance:restore:"+rec.OpID, "target", "other").Err())
	require.ErrorIs(t, e.m.Confirm(context.Background(), rec.OpID), errBadRecordNames)
	e.waitStep(rec.OpID, StepUnknown)
	assert.False(t, e.slot.isHeld())
}

// 中止の結末の段を書けなければ、誤りを返し、書けるまで裏で続ける (#4575)。
func TestAbort_FinalStepNotWritten(t *testing.T) {
	e := newEnv(t)
	rec, _ := e.prepare()
	fails := 0
	e.m.failStep = func(to string) error {
		// 裏で続ける側 (回復) の書き込みも 1 回失敗させる。
		if to == StepAborted && fails < 2 {
			fails++
			return errors.New("redis: write failed")
		}
		return nil
	}
	require.Error(t, e.m.Abort(context.Background(), rec.OpID))
	e.endedUnchanged(rec.OpID)
	got, err := e.store.Get(context.Background(), rec.OpID)
	require.NoError(t, err)
	assert.Equal(t, "aborted by the administrator", got.Error)
}

// 中止の段が書けたかを確かめられないうちに誤りを返しても、操作は残らない (#4575)。
func TestAbort_OutcomeUnknown(t *testing.T) {
	e := newEnv(t)
	rec, _ := e.prepare()
	e.replayStepTo(StepAborting)
	stop := e.failCmd("lrange")
	require.Error(t, e.m.Abort(context.Background(), rec.OpID))
	require.True(t, e.replayed())
	stop()
	e.endedUnchanged(rec.OpID)
}

// 応答が失われて送り直した中止は、行が読めれば書けたと分かるので、その場で終わる。
func TestAbort_ReplayedStep(t *testing.T) {
	e := newEnv(t)
	rec, _ := e.prepare()
	e.replayStepTo(StepAborting)
	require.NoError(t, e.m.Abort(context.Background(), rec.OpID))
	require.True(t, e.replayed())
	e.endedUnchanged(rec.OpID)
}
