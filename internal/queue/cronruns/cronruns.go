// Package cronruns records when each periodic (cron) job last ran and reads
// the records back (#3050).
//
// 定期的な後片付けが止まっても、それを見る場所が無かった。cron を登録した
// プロセスが一覧を Redis に書き、job が走るたびに最後の 1 回分を上書きする。
// 読む側 (管理 API・self-check・`elythia doctor`) は Redis だけを読むので、
// queue を動かしていないプロセスからも読める。
package cronruns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/robfig/cron/v3"
)

// Run results.
const (
	// ResultRunning is a run that started and has not finished. 落ちたプロセスの
	// 回はこのまま残り、予定を過ぎると止まったと判定される。
	ResultRunning = "running"
	// ResultSuccess is a run whose handler returned nil.
	ResultSuccess = "success"
	// ResultFailure is a run whose handler returned an error.
	ResultFailure = "failure"
	// ResultAborted is a run whose context was canceled (the process stopped,
	// the workers were scaled down, or the job lost its lock; Finish was given
	// ErrAborted). 失敗とは数えない。
	ResultAborted = "aborted"
)

// ErrAborted is passed to Finish for a run whose context was canceled.
var ErrAborted = errors.New("cronruns: run aborted by stopping")

// maxErrorLen bounds the stored error message.
const maxErrorLen = 300

// staleGrace is added to the second missed fire before a job counts as
// stopped. 予定の時刻ちょうどに積んでも、worker が拾うまでには少し掛かる。
const staleGrace = time.Minute

// cronParser parses the same 5-field cron syntax as mkq (and BullMQ's
// cron-parser): no seconds field, descriptors such as @daily allowed.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Schedule is one registered cron job as stored in the schedule hash.
type Schedule struct {
	Cron string `json:"cron"`
	// RegisteredAt is when this cron expression was first registered.
	// 同じ式で登録し直しても変えない (再起動のたびに進めると、一度も走らない
	// job を「まだ予定の前」と読み続けてしまう)。
	RegisteredAt time.Time `json:"registeredAt"`
}

// Run is the record of the last run of a job.
type Run struct {
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// DurationMs is 0 while the run is in progress.
	DurationMs int64  `json:"durationMs"`
	Result     string `json:"result"`
	Error      string `json:"error,omitempty"`
	// Processed is the count the job reported (queue.ReportProcessed), or nil
	// when it did not report one.
	Processed *int64 `json:"processed,omitempty"`
	// LastSuccessAt is when the last successful run finished.
	LastSuccessAt *time.Time `json:"lastSuccessAt,omitempty"`
	// LastActiveAt is when the last run that reported a positive count
	// finished (「走った」と「何かした」を分ける)。
	LastActiveAt *time.Time `json:"lastActiveAt,omitempty"`
}

// Status is a registered job with its last run, as the readers see it.
type Status struct {
	TaskType     string
	Cron         string
	RegisteredAt time.Time
	// Last is nil when the job has not run since it was registered.
	Last *Run
	// NextRunAt is the next fire after now, or nil when Cron cannot be parsed.
	NextRunAt *time.Time
	// Stale reports that the job has not started for two scheduled fires
	// since it last started (or since it was registered).
	Stale bool
	// Failed reports that the last finished run failed.
	Failed bool
}

// Store reads and writes the records in Redis.
type Store struct {
	rdb    redis.UniversalClient
	prefix string
	now    func() time.Time
	loc    *time.Location
}

// NewStore returns a Store using keys under prefix (the Redis key prefix of
// the configuration). It returns nil when rdb is nil; every method of a nil
// Store does nothing.
func NewStore(rdb redis.UniversalClient, prefix string) *Store {
	if rdb == nil {
		return nil
	}
	// cron の時刻は mkq と同じくプロセスの TZ (time.Local) で読む。
	return &Store{rdb: rdb, prefix: prefix, now: time.Now, loc: time.Local}
}

func (s *Store) schedulesKey() string { return s.prefix + "cron:schedules" }
func (s *Store) runsKey() string      { return s.prefix + "cron:runs" }

// PublishSchedules writes specs (task type to cron expression) as the
// registered schedules, keeping the registration time of an unchanged
// expression. With prune it also removes the schedules and run records of task
// types not in specs (pass false when a registration failed, so a cron not
// tried this time does not disappear).
//
// 外したプラグインの cron や名前を変えた job は、一覧から消えるので止まったと
// 扱わない。cron を登録する全部のプロセスが同じ一覧で書く。
func (s *Store) PublishSchedules(ctx context.Context, specs map[string]string, prune bool) error {
	if s == nil {
		return nil
	}
	existing, err := s.rdb.HGetAll(ctx, s.schedulesKey()).Result()
	if err != nil {
		return fmt.Errorf("cronruns: read schedules: %w", err)
	}
	now := s.now().UTC()
	pipe := s.rdb.TxPipeline()
	for taskType, spec := range specs {
		sch := Schedule{Cron: spec, RegisteredAt: now}
		var old Schedule
		if raw, ok := existing[taskType]; ok && json.Unmarshal([]byte(raw), &old) == nil && old.Cron == spec && !old.RegisteredAt.IsZero() {
			sch.RegisteredAt = old.RegisteredAt
		}
		b, err := json.Marshal(sch)
		if err != nil {
			return fmt.Errorf("cronruns: encode schedule: %w", err)
		}
		pipe.HSet(ctx, s.schedulesKey(), taskType, b)
	}
	var stale []string
	for taskType := range existing {
		if _, ok := specs[taskType]; !ok && prune {
			stale = append(stale, taskType)
		}
	}
	if len(stale) > 0 {
		pipe.HDel(ctx, s.schedulesKey(), stale...)
		pipe.HDel(ctx, s.runsKey(), stale...)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("cronruns: write schedules: %w", err)
	}
	return nil
}

// Start records that a run of taskType started and returns its start time,
// which Finish takes.
func (s *Store) Start(ctx context.Context, taskType string) (time.Time, error) {
	if s == nil {
		return time.Time{}, nil
	}
	started := s.now().UTC()
	prev, err := s.read(ctx, taskType)
	if err != nil {
		return started, err
	}
	run := Run{StartedAt: started, Result: ResultRunning}
	if prev != nil {
		run.LastSuccessAt, run.LastActiveAt = prev.LastSuccessAt, prev.LastActiveAt
	}
	return started, s.write(ctx, taskType, run)
}

// Finish records how the run of taskType that started at started ended.
// processed is nil when the job did not report a count.
//
// 後から始まった回が既に記録を上書きしていたら (前の回が長引いたとき)、
// 最後の成功と最後に何かした時刻だけを足し、後の回の記録は残す。
func (s *Store) Finish(ctx context.Context, taskType string, started time.Time, runErr error, processed *int64) error {
	if s == nil {
		return nil
	}
	finished := s.now().UTC()
	prev, err := s.read(ctx, taskType)
	if err != nil {
		return err
	}
	run := Run{StartedAt: started}
	if prev != nil {
		run = *prev
	}
	mine := prev == nil || prev.StartedAt.Equal(started)
	if mine {
		run.StartedAt = started
		run.FinishedAt = &finished
		run.DurationMs = finished.Sub(started).Milliseconds()
		run.Processed = processed
		run.Error = ""
		run.Result = ResultSuccess
		switch {
		case errors.Is(runErr, ErrAborted):
			run.Result = ResultAborted
		case runErr != nil:
			run.Result = ResultFailure
			run.Error = truncate(runErr.Error())
		}
	}
	if runErr == nil {
		run.LastSuccessAt = &finished
		if processed != nil && *processed > 0 {
			run.LastActiveAt = &finished
		}
	}
	return s.write(ctx, taskType, run)
}

func (s *Store) read(ctx context.Context, taskType string) (*Run, error) {
	raw, err := s.rdb.HGet(ctx, s.runsKey(), taskType).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cronruns: read run: %w", err)
	}
	var r Run
	if json.Unmarshal([]byte(raw), &r) != nil {
		// 読めない記録は無いものとして書き直す。
		return nil, nil
	}
	return &r, nil
}

func (s *Store) write(ctx context.Context, taskType string, r Run) error {
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("cronruns: encode run: %w", err)
	}
	if err := s.rdb.HSet(ctx, s.runsKey(), taskType, b).Err(); err != nil {
		return fmt.Errorf("cronruns: write run: %w", err)
	}
	return nil
}

// List returns the registered jobs with their last runs, ordered by task
// type.
func (s *Store) List(ctx context.Context) ([]Status, error) {
	if s == nil {
		return nil, nil
	}
	var schedCmd, runsCmd *redis.MapStringStringCmd
	if _, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		schedCmd = p.HGetAll(ctx, s.schedulesKey())
		runsCmd = p.HGetAll(ctx, s.runsKey())
		return nil
	}); err != nil {
		return nil, fmt.Errorf("cronruns: list: %w", err)
	}
	runs := runsCmd.Val()
	now := s.now()
	out := make([]Status, 0, len(schedCmd.Val()))
	for taskType, raw := range schedCmd.Val() {
		var sch Schedule
		if json.Unmarshal([]byte(raw), &sch) != nil {
			continue
		}
		st := Status{TaskType: taskType, Cron: sch.Cron, RegisteredAt: sch.RegisteredAt}
		if rawRun, ok := runs[taskType]; ok {
			var r Run
			if json.Unmarshal([]byte(rawRun), &r) == nil {
				st.Last = &r
			}
		}
		st.Failed = st.Last != nil && st.Last.Result == ResultFailure
		if sched, err := cronParser.Parse(sch.Cron); err == nil {
			next := sched.Next(now.In(s.loc))
			st.NextRunAt = &next
			ref := sch.RegisteredAt
			if st.Last != nil {
				ref = st.Last.StartedAt
			}
			// 1 回の遅れでは止まったとしない。長い処理や再起動が重なると、1 回分は
			// 普通に飛ぶ。2 回分の予定を過ぎても始まっていなければ止まっている。
			due := sched.Next(sched.Next(ref.In(s.loc)))
			st.Stale = now.After(due.Add(staleGrace))
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskType < out[j].TaskType })
	return out, nil
}

func truncate(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxErrorLen {
		return s
	}
	return string(r[:maxErrorLen])
}

// SetClockForTest overrides the time source and the cron time zone.
func (s *Store) SetClockForTest(now func() time.Time, loc *time.Location) {
	s.now, s.loc = now, loc
}
