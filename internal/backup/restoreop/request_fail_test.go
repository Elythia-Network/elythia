package restoreop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/backup"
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

// endedUnchanged waits for opID to end at step, with the current database
// in place, the new one dropped and the job slot given back.
func (e *env) endedUnchanged(opID, step string) {
	e.t.Helper()
	e.waitStep(opID, step)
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
	e.endedUnchanged(rec.OpID, StepAborted)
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
	e.endedUnchanged(rec.OpID, StepAborted)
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
	e.endedUnchanged(rec.OpID, StepAborted)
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
	e.endedUnchanged(rec.OpID, StepAborted)
}

// 応答が失われて送り直した中止は、行が読めれば書けたと分かるので、その場で終わる。
func TestAbort_ReplayedStep(t *testing.T) {
	e := newEnv(t)
	rec, _ := e.prepare()
	e.replayStepTo(StepAborting)
	require.NoError(t, e.m.Abort(context.Background(), rec.OpID))
	require.True(t, e.replayed())
	e.endedUnchanged(rec.OpID, StepAborted)
}

// startPreparing prepares an operation without waiting for it to be ready.
func (e *env) startPreparing() *Record {
	e.t.Helper()
	rec, _, err := e.m.Prepare(context.Background(), PrepareRequest{GenerationID: "20261010T120000Z", UserID: "u1", Token: "t"})
	require.NoError(e.t, err)
	return rec
}

// 入れ替える前の中止で結末の段を書けなくても、書けるまで続ける (#4575)。
func TestAbortBeforeSwitch_FinalStepNotWritten(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	e.db.switchErr = func(int) error { return errors.New("being accessed by other users") }
	rec, _ := e.prepare()
	e.m.failStep = newFailOnce(StepAborted).hook
	require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
	e.endedUnchanged(rec.OpID, StepAborted)
	got, err := e.store.Get(context.Background(), rec.OpID)
	require.NoError(t, err)
	assert.Equal(t, "being accessed by other users", got.Error)
}

// 期限切れの段が書けていなければ書けるまで続け、応答だけ失われたのなら書けたとして
// 進む (#4575)。
func TestExpire_StepNotWritten(t *testing.T) {
	short := func(o *Options) { o.ReadyTimeout = 30 * time.Millisecond }
	t.Run("not sent", func(t *testing.T) {
		e := newEnv(t, short)
		e.m.failStep = newFailOnce(StepAborting).hook
		e.endedUnchanged(e.startPreparing().OpID, StepExpired)
	})
	t.Run("not run", func(t *testing.T) {
		e := newEnv(t, short)
		var dropped atomic.Int32
		e.interceptCmd(func(cmd redis.Cmder) error {
			if stepScriptTo(cmd, StepAborting) && dropped.Add(1) <= 2 {
				return errors.New("i/o timeout")
			}
			return nil
		})
		e.endedUnchanged(e.startPreparing().OpID, StepExpired)
		assert.EqualValues(t, 3, dropped.Load())
	})
	t.Run("reply lost", func(t *testing.T) {
		e := newEnv(t, short)
		e.replayStepTo(StepAborting)
		e.endedUnchanged(e.startPreparing().OpID, StepExpired)
		require.True(t, e.replayed())
	})
	t.Run("reply lost and the journal unreadable for a while", func(t *testing.T) {
		e := newEnv(t, short)
		e.replayStepTo(StepAborting)
		var reads atomic.Int32
		e.interceptCmd(func(cmd redis.Cmder) error {
			if cmd.Name() == "lrange" && e.replayed() && reads.Add(1) <= 2 {
				return errors.New("ERR not available")
			}
			return nil
		})
		e.endedUnchanged(e.startPreparing().OpID, StepExpired)
		require.Greater(t, reads.Load(), int32(2))
	})
}

// 記録が消えていれば、知らせて枠を返す。
func TestExpire_RecordGone(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.ReadyTimeout = 30 * time.Millisecond })
	var opID atomic.Value
	var gone atomic.Bool
	e.interceptCmd(func(cmd redis.Cmder) error {
		// 期限切れの段を送る直前に、1 回だけ記録を消す。
		if stepScriptTo(cmd, StepAborting) && gone.CompareAndSwap(false, true) {
			for opID.Load() == nil {
				time.Sleep(time.Millisecond)
			}
			e.mr.Del("p:elythia:maintenance:restore:" + opID.Load().(string))
		}
		return nil
	})
	opID.Store(e.startPreparing().OpID)
	require.Eventually(t, func() bool { return !e.slot.isHeld() }, 5*time.Second, 5*time.Millisecond)
	e.mu.Lock()
	defer e.mu.Unlock()
	require.True(t, gone.Load())
	require.Len(t, e.notes, 1)
	assert.Contains(t, e.notes[0], "its record is gone")
}

// 作る前に落ちた準備の結末を書き直すときも、同じ名前の別の DB を消さない。
func TestPrepare_FinalStepNotWrittenKeepsADatabaseItDidNotCreate(t *testing.T) {
	e := newEnv(t)
	// fakeDB が作る DB を、別の作業が先に作ったものに見立てる。
	e.db.fail["restoreInto"] = fmt.Errorf("%w: it already exists", backup.ErrRestoreNotCreated)
	e.m.failStep = newFailOnce(StepFailed).hook
	rec := e.startPreparing()
	got := e.waitStep(rec.OpID, StepFailed)
	assert.Contains(t, got.Error, "already exists")
	assert.Contains(t, e.db.names(), rec.Target)
	require.Eventually(t, func() bool { return !e.slot.isHeld() }, 5*time.Second, 5*time.Millisecond)
	j := e.finalJournal(rec.OpID)
	assert.Contains(t, j[len(j)-1].Message, "was not created")
}

// 書けないまま止めても、片付けの待ちは残らない。書けない間も Poll ごとにしか試さない。
func TestSettle_StopsWithTheService(t *testing.T) {
	const poll = 20 * time.Millisecond
	e := newEnv(t, func(o *Options) { o.Poll = poll })
	rec, _ := e.prepare()
	var tries atomic.Int32
	e.m.failStep = func(to string) error {
		if to == StepAborted {
			tries.Add(1)
			return errors.New("redis: write failed")
		}
		return nil
	}
	began := time.Now()
	require.Error(t, e.m.Abort(context.Background(), rec.OpID))
	require.Eventually(t, func() bool { return tries.Load() >= 4 }, 5*time.Second, time.Millisecond)
	assert.LessOrEqual(t, int64(tries.Load()), int64(time.Since(began)/poll)+2, "it waits between the tries")
	assert.True(t, e.slot.isHeld())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.stop()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the service does not stop")
	}
}

// 準備中の中止が書けたか分からなければ誤りを返し、書けていたと分かれば準備を止める
// (#4575)。
func TestAbort_PreparingOutcomeUnknown(t *testing.T) {
	e := newEnv(t)
	e.db.block = make(chan struct{})
	rec := e.startPreparing()
	e.replayStepTo(StepAborting)
	stop := e.failCmd("lrange")
	require.Error(t, e.m.Abort(context.Background(), rec.OpID))
	require.True(t, e.replayed())
	stop()
	// block を閉じないので、準備は止められたときだけ終わる。
	e.endedUnchanged(rec.OpID, StepAborted)
}

// 準備が先に ready にしていたなら、書けたか分からない中止で期限の待ちを止めない。
func TestAbort_PreparingOutcomeUnknownLosesToReady(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.ReadyTimeout = 200 * time.Millisecond })
	e.db.block = make(chan struct{})
	rec := e.startPreparing()
	var once sync.Once
	var unreadable atomic.Bool
	e.interceptCmd(func(cmd redis.Cmder) error {
		if stepScriptTo(cmd, StepAborting) {
			once.Do(func() {
				close(e.db.block)
				for i := 0; i < 5000 && e.mr.HGet("p:elythia:maintenance:restore:"+rec.OpID, "step") != StepReady; i++ {
					time.Sleep(time.Millisecond)
				}
				unreadable.Store(true)
			})
		}
		if cmd.Name() == "lrange" && unreadable.Load() {
			return errors.New("ERR not available")
		}
		return nil
	})
	require.ErrorIs(t, e.m.Abort(context.Background(), rec.OpID), ErrStep)
	unreadable.Store(false)
	e.endedUnchanged(rec.OpID, StepExpired)
}

// 止めずに回復したときは、起動し直したとは書かない。
func TestSettle_ReasonIsNotARestart(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	rec, _ := e.prepare()
	stop := e.failCmd("hgetall")
	require.Error(t, e.m.Confirm(context.Background(), rec.OpID))
	stop()
	got := e.waitStep(rec.OpID, StepAborted)
	assert.Equal(t, "the record could not be read or written before the switch", got.Error)
}

// readyUnknown prepares an operation whose ready was written while its reply
// was lost and the journal cannot be read, until the returned function is
// called.
func (e *env) readyUnknown(start func() *Record) (rec *Record, readable func()) {
	e.t.Helper()
	e.replayStepTo(StepReady)
	var reads atomic.Int32
	var open atomic.Bool
	e.interceptCmd(func(cmd redis.Cmder) error {
		if cmd.Name() == "lrange" && !open.Load() {
			reads.Add(1)
			return errors.New("ERR not available")
		}
		return nil
	})
	rec = start()
	// 1 回で諦めずに、確かめ続けている。
	require.Eventually(e.t, func() bool { return reads.Load() >= 3 }, 5*time.Second, time.Millisecond)
	require.True(e.t, e.replayed())
	return rec, func() { open.Store(true) }
}

// ready が書けたか分からない間は、作った DB を消さず、操作を終わらせない。その間の
// 確定は、そのまま最後まで進む (#4575)。
func TestPrepare_ReadyOutcomeUnknown(t *testing.T) {
	t.Run("restore confirmed meanwhile", func(t *testing.T) {
		e := newEnv(t)
		e.process("p1")
		rec, readable := e.readyUnknown(e.startPreparing)
		assert.Contains(t, e.db.names(), rec.Target)
		require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
		e.waitStep(rec.OpID, StepDone)
		readable()
		e.stop()
		assert.Equal(t, StepDone, e.waitStep(rec.OpID, StepDone).Step)
		assert.Contains(t, e.db.content(testDB), "restored:")
		assert.Empty(t, e.db.drops)
	})
	t.Run("rollback confirmed meanwhile", func(t *testing.T) {
		e := newEnv(t)
		e.withKept()
		e.process("p1")
		kept := e.db.content(keptDB)
		rec, readable := e.readyUnknown(func() *Record {
			rec, _ := e.rollback()
			return rec
		})
		require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
		e.waitStep(rec.OpID, StepDone)
		readable()
		e.stop()
		e.waitStep(rec.OpID, StepDone)
		assert.Equal(t, kept, e.db.content(testDB))
	})
	t.Run("aborted meanwhile", func(t *testing.T) {
		e := newEnv(t)
		rec, readable := e.readyUnknown(e.startPreparing)
		require.NoError(t, e.m.Abort(context.Background(), rec.OpID))
		readable()
		e.endedUnchanged(rec.OpID, StepAborted)
	})
	t.Run("expires once it is known", func(t *testing.T) {
		e := newEnv(t, func(o *Options) { o.ReadyTimeout = 30 * time.Millisecond })
		rec, readable := e.readyUnknown(e.startPreparing)
		assert.Equal(t, StepReady, e.waitStep(rec.OpID, StepReady, StepFailed, StepAborted).Step)
		readable()
		e.endedUnchanged(rec.OpID, StepExpired)
	})
	t.Run("service stopped meanwhile", func(t *testing.T) {
		e := newEnv(t)
		rec, _ := e.readyUnknown(e.startPreparing)
		e.stop()
		// 何もせずに残し、起動時の回復に任せる。
		assert.Equal(t, StepReady, e.waitStep(rec.OpID, StepReady).Step)
		assert.Contains(t, e.db.names(), rec.Target)
	})
}

// ready の段が書けていなければ、書けるまで続ける。
func TestPrepare_ReadyNotWritten(t *testing.T) {
	e := newEnv(t)
	e.process("p1")
	e.m.failStep = newFailOnce(StepReady).hook
	rec, _ := e.prepare()
	require.NoError(t, e.m.Confirm(context.Background(), rec.OpID))
	e.waitStep(rec.OpID, StepDone)
}

// ready を書けない間に準備中の中止が来たら、作った DB を消して終わる。中止で準備の
// ctx が止まっても、後始末をする者は準備の側にしかいない。
func TestPrepare_AbortedWhileReadyCannotBeWritten(t *testing.T) {
	e := newEnv(t)
	var tries atomic.Int32
	var writable atomic.Bool
	e.m.failStep = func(to string) error {
		if to == StepReady && !writable.Load() {
			tries.Add(1)
			return errors.New("redis: write failed")
		}
		return nil
	}
	rec := e.startPreparing()
	require.Eventually(t, func() bool { return tries.Load() >= 2 }, 5*time.Second, time.Millisecond)
	require.NoError(t, e.m.Abort(context.Background(), rec.OpID))
	// 中止の後も、書けない間は確かめ続ける。
	n := tries.Load()
	require.Eventually(t, func() bool { return tries.Load() >= n+2 }, 5*time.Second, time.Millisecond)
	writable.Store(true)
	e.endedUnchanged(rec.OpID, StepAborted)
}

// ready を書けない状態が続いたら、運営者に 1 回だけ知らせる。
func TestPrepare_ReadyNotWrittenNotifiesOnce(t *testing.T) {
	start := time.Now()
	var clock atomic.Int64
	e := newEnv(t, func(o *Options) {
		o.Now = func() time.Time { return start.Add(time.Duration(clock.Load())) }
	})
	var tries atomic.Int32
	var writable atomic.Bool
	e.m.failStep = func(to string) error {
		if to == StepReady && !writable.Load() {
			tries.Add(1)
			return errors.New("OOM command not allowed when used memory > 'maxmemory'")
		}
		return nil
	}
	notes := func() []string {
		e.mu.Lock()
		defer e.mu.Unlock()
		return append([]string(nil), e.notes...)
	}
	rec := e.startPreparing()
	require.Eventually(t, func() bool { return tries.Load() >= 2 }, 5*time.Second, time.Millisecond)
	require.Empty(t, notes())
	clock.Store(int64(stalledNotifyAfter))
	n := tries.Load()
	require.Eventually(t, func() bool { return tries.Load() >= n+4 }, 5*time.Second, time.Millisecond)
	require.Len(t, notes(), 1)
	assert.Contains(t, notes()[0], rec.OpID)
	writable.Store(true)
	e.waitStep(rec.OpID, StepReady)
}
