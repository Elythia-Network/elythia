package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Side is which commit a run measured.
type Side string

// The two sides of a comparison.
const (
	SideBase Side = "base"
	SideHead Side = "head"
)

// RunSet describes one comparison: the two commits, the conditions and the
// runs. It is read from run.json at the top of the results directory.
type RunSet struct {
	Base            Commit `json:"base"`
	Head            Commit `json:"head"`
	Scenario        string `json:"scenario"`
	Rounds          int    `json:"rounds"`
	DeliveryEnabled bool   `json:"deliveryEnabled,omitempty"`
	// TimelineCache is whether Elythia's timeline cache (enableTimelineCache)
	// was on (#4453). Nil for results written before it was recorded.
	TimelineCache *bool             `json:"timelineCache,omitempty"`
	Runner        map[string]string `json:"runner,omitempty"`
	Labels        *Labels           `json:"labels,omitempty"`
	Runs          []*Run            `json:"-"`
}

// Labels are the display names of base and head.
type Labels struct {
	Base string `json:"base"`
	Head string `json:"head"`
}

// Commit is one side of the comparison.
type Commit struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// RunMeta is meta.json of one run directory.
type RunMeta struct {
	Side      Side   `json:"side"`
	Round     int    `json:"round"`
	Completed bool   `json:"completed"`
	Reason    string `json:"reason,omitempty"`
}

// Run is one measurement: one side in one round.
type Run struct {
	Dir       string
	Meta      RunMeta
	Endpoints map[string]EndpointResult
	// Dropped is k6's dropped_iterations over the whole run: iterations the
	// load generator could not start, so the load was lower than requested.
	// Each endpoint's share is in EndpointResult.Dropped.
	Dropped   int64
	Resources map[string]ResourceUsage
	// K6CPU is the CPU throttling of the load generator's container (k6), one
	// sample a second, used to tell when k6 rather than the server set the
	// latency of an endpoint (#3656).
	K6CPU []ThrottleSample
	// Delivery is an optional receiver fixture summary, separate from k6
	// endpoint metrics and resource samples.
	Delivery      *DeliveryStats
	DeliveryError string
	// Startup is how the app started and idled before the load (#4452).
	Startup StartupStats
	// Memory is memory.csv of a long run (run.sh --soak, #4457); nil for the
	// other runs.
	Memory []MemorySample
	// Drain is drain.json of a run with remote followers (--endpoints
	// mixed, #4455); nil for the other endpoint sets.
	Drain *DrainStats
}

// DrainStats is how long, after the load ended, the deliveries of the notes
// created during the load took to reach the receiver (#4455).
type DrainStats struct {
	// Expected is the notes the load created (counted in the database) times
	// the remote followers of each user, Received what the receiver had taken
	// when the wait ended.
	Expected int64 `json:"expected"`
	Received int64 `json:"received"`
	// DrainSeconds is from the end of the notes-create window to the arrival
	// of the last expected delivery, as the receiver recorded it, and 0 when
	// they had all arrived within the window. Nil when the deliveries did not
	// all arrive before the wait timed out.
	DrainSeconds *float64 `json:"drainSeconds"`
	// ReceiverPeriods and ReceiverThrottled are the receiver's CPU periods
	// (nr_periods) and the periods it was throttled in (nr_throttled) from
	// before the load until the wait ended; nil when the cgroup has no cpu
	// controller.
	ReceiverPeriods   *int64 `json:"receiverPeriods"`
	ReceiverThrottled *int64 `json:"receiverThrottled"`
}

// StartupStats is startup.json of one run: the time from the app's container
// start to its first healthy answer, and what it used while idle for
// IdleSeconds after that, before any load (#4452).
type StartupStats struct {
	ReadySeconds float64 `json:"readySeconds"`
	// FirstPollSeconds is when the first poll of /healthz was sent, from the
	// container's start, and ReadyPolls how many polls it took. When the
	// first poll was answered, ReadySeconds is only an upper bound.
	FirstPollSeconds float64 `json:"firstPollSeconds"`
	ReadyPolls       int     `json:"readyPolls"`
	IdleSeconds      float64 `json:"idleSeconds"`
	// IdleCPUUsec is the CPU time (usage_usec of cpu.stat) used while idle.
	IdleCPUUsec int64 `json:"idleCpuUsec"`
	// IdleMemoryBytes is memory.current at the end of the idle time (with
	// the page cache), IdleAnonBytes the anon line of memory.stat.
	IdleMemoryBytes int64 `json:"idleMemoryBytes"`
	IdleAnonBytes   int64 `json:"idleAnonBytes"`
}

// validate rejects a startup.json that does not describe a measurement.
func (s StartupStats) validate() error {
	switch {
	case s.ReadySeconds <= 0:
		return fmt.Errorf("readySeconds is %v, want more than 0", s.ReadySeconds)
	case s.ReadyPolls < 1:
		return fmt.Errorf("readyPolls is %d, want 1 or more", s.ReadyPolls)
	case s.FirstPollSeconds < 0 || s.FirstPollSeconds > s.ReadySeconds:
		return fmt.Errorf("firstPollSeconds is %v, want 0 to readySeconds (%v)", s.FirstPollSeconds, s.ReadySeconds)
	case s.IdleSeconds <= 0:
		return fmt.Errorf("idleSeconds is %v, want more than 0", s.IdleSeconds)
	case s.IdleCPUUsec < 0:
		return fmt.Errorf("idleCpuUsec is %d, want 0 or more", s.IdleCPUUsec)
	case s.IdleMemoryBytes <= 0 || s.IdleAnonBytes <= 0:
		return fmt.Errorf("idle memory is %d (anon %d), want more than 0", s.IdleMemoryBytes, s.IdleAnonBytes)
	}
	return nil
}

// DeliveryStats is the outbound delivery artifact produced from receiver stats.
// Counts are descriptive; benchcompare does not apply performance thresholds.
type DeliveryStats struct {
	Finalized               bool     `json:"finalized"`
	Expected                uint64   `json:"expected"`
	Attempts                uint64   `json:"attempts"`
	Verified                uint64   `json:"verified"`
	Pending                 uint64   `json:"pending"`
	Valid                   uint64   `json:"valid"`
	Unique                  uint64   `json:"unique"`
	Duplicates              uint64   `json:"duplicates"`
	Invalid                 uint64   `json:"invalid"`
	ContentMismatch         uint64   `json:"contentMismatch"`
	Unexpected              uint64   `json:"unexpected"`
	UnexpectedAttempts      uint64   `json:"unexpectedAttempts"`
	Missing                 uint64   `json:"missing"`
	ThroughputJobs          *uint64  `json:"throughputJobs,omitempty"`
	ThroughputJobsPerSecond *float64 `json:"throughputJobsPerSecond,omitempty"`
	DrainSeconds            *float64 `json:"drainSeconds,omitempty"`
	ArtifactStatus          string   `json:"status,omitempty"`
	ArtifactReasons         []string `json:"reasons,omitempty"`
}

// EndpointResult is what one run measured for one endpoint.
type EndpointResult struct {
	Requests int64
	// Failed counts the requests k6 marks http_req_failed: error and
	// timeout responses, and by default every status outside 200-399
	// (including 429).
	Failed      int64
	RateLimited int64
	Timeouts    int64
	// Dropped is dropped_iterations of the endpoint's scenario: iterations
	// the arrival rate asked for but k6 could not start, because every VU was
	// still waiting for a response (#3656).
	Dropped int64
	// Latencies of the successful responses in milliseconds by stat name
	// ("med", "p(95)", "p(99)").
	Latency map[string]float64
	// WindowStartMs and WindowEndMs are when the endpoint's scenario was
	// scheduled to start and end, in Unix milliseconds (the clock of the
	// resource samples).
	WindowStartMs, WindowEndMs int64
}

// ThrottleSample is one sample of a container's cumulative CPU throttling
// counters from cpu.stat.
type ThrottleSample struct {
	TimeMs int64
	// Periods is nr_periods: the enforcement periods (100ms) in which the
	// container was runnable.
	Periods int64
	// Throttled is nr_throttled: the periods in which it used up its quota
	// and was stopped until the next period.
	Throttled int64
}

// k6Container is the name the runner gives the load generator's container in
// resources.csv.
const k6Container = "k6"

// receiverContainer is the delivery receiver of --endpoints mixed (#4455) in
// resources.csv. Like k6 it is part of the bench, not of the server compared:
// it takes the same deliveries on both sides.
const receiverContainer = "blackhole"

// ResourceUsage is what one run measured for one container.
type ResourceUsage struct {
	// CPUSeconds is the CPU time used during the run.
	CPUSeconds float64
	// CPUPercent is CPUSeconds over the wall time, where one core is 100%.
	CPUPercent float64
	// MemoryPeakBytes is the largest memory.peak of the cgroup.
	MemoryPeakBytes int64
	// HeapInuseMaxBytes is the largest Go heap in use. HasHeap is false when
	// no sample had one (every container but the app).
	HeapInuseMaxBytes int64
	HasHeap           bool
}

// latencyStats are the latency stats read from the k6 summary, in the order
// they are reported. The scenario must set summaryTrendStats to them.
var latencyStats = []string{"med", "p(95)", "p(99)"}

// errMeasurement marks a run whose measurement did not hold (a container
// restarted during the run): the run is incomparable, not unreadable.
var errMeasurement = errors.New("measurement did not hold")

// loadRunSet reads run.json and every run directory below dir. A
// subdirectory without meta.json (logs, profiles) is not a run.
func loadRunSet(dir string) (*RunSet, error) {
	var rs RunSet
	if err := readJSON(filepath.Join(dir, "run.json"), &rs); err != nil {
		return nil, err
	}
	if rs.Labels != nil && (strings.TrimSpace(rs.Labels.Base) == "" || strings.TrimSpace(rs.Labels.Head) == "") {
		return nil, errors.New("run.json: labels must name both base and head")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read results: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		if _, err := os.Stat(filepath.Join(sub, "meta.json")); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		run, err := loadRun(sub)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		rs.Runs = append(rs.Runs, run)
	}
	// 実行の順番ではなく (ラウンド, 側) で並べ、出力を入力の並びに依存させない
	sort.Slice(rs.Runs, func(i, j int) bool {
		a, b := rs.Runs[i].Meta, rs.Runs[j].Meta
		if a.Round != b.Round {
			return a.Round < b.Round
		}
		return a.Side < b.Side
	})
	if len(rs.Runs) == 0 {
		return nil, errors.New("no run directories")
	}
	return &rs, nil
}

// loadRun reads one run directory. A run that did not complete keeps only its
// meta: its numbers are not used.
func loadRun(dir string) (*Run, error) {
	run := &Run{Dir: dir}
	if err := readJSON(filepath.Join(dir, "meta.json"), &run.Meta); err != nil {
		return nil, err
	}
	if run.Meta.Side != SideBase && run.Meta.Side != SideHead {
		return nil, fmt.Errorf("meta.json: side is %q, want base or head", run.Meta.Side)
	}
	if run.Meta.Round < 1 {
		return nil, fmt.Errorf("meta.json: round is %d, want 1 or more", run.Meta.Round)
	}
	var err error
	run.DeliveryError, err = readOptionalText(filepath.Join(dir, "delivery-error.txt"))
	if err != nil {
		return nil, fmt.Errorf("delivery-error.txt: %w", err)
	}
	if !run.Meta.Completed {
		return run, nil
	}
	run.Delivery, err = readDeliveryStats(filepath.Join(dir, "delivery.json"))
	if err != nil {
		return nil, fmt.Errorf("delivery.json: %w", err)
	}
	// 起動と待機の記録は、計測を終えた回には必ずある (run.sh が書けなければ回ごと失敗にする)。
	// 無い回を 0 と読むと、速く起動したように見える
	if err := readJSON(filepath.Join(dir, "startup.json"), &run.Startup); err != nil {
		return nil, err
	}
	if err := run.Startup.validate(); err != nil {
		return nil, fmt.Errorf("startup.json: %w", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drain.json")); err == nil {
		run.Drain = &DrainStats{}
		if err := readJSON(filepath.Join(dir, "drain.json"), run.Drain); err != nil {
			return nil, err
		}
		d := run.Drain
		if d.Expected <= 0 || d.Received < 0 || (d.DrainSeconds != nil && *d.DrainSeconds < 0) ||
			(d.ReceiverThrottled != nil && *d.ReceiverThrottled < 0) || (d.ReceiverPeriods != nil && *d.ReceiverPeriods < 0) {
			return nil, fmt.Errorf("drain.json: expected %d, received %d: want expected above 0 and no negative values", d.Expected, d.Received)
		}
		// 届ききった (秒数がある) のに受けた数が足りないのは、記録の誤り
		if d.DrainSeconds != nil && d.Received < d.Expected {
			return nil, fmt.Errorf("drain.json: drained with received %d below expected %d", d.Received, d.Expected)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("drain.json: %w", err)
	}
	if run.Memory, err = readMemory(filepath.Join(dir, "memory.csv")); err != nil {
		return nil, fmt.Errorf("memory.csv: %w", err)
	}
	var summary k6Summary
	if err := readJSON(filepath.Join(dir, "k6-summary.json"), &summary); err != nil {
		return nil, err
	}
	run.Endpoints, run.Dropped, err = summary.endpoints()
	if err != nil {
		return nil, fmt.Errorf("k6-summary.json: %w", err)
	}
	f, err := os.Open(filepath.Join(dir, "resources.csv"))
	if err != nil {
		return nil, fmt.Errorf("open resources: %w", err)
	}
	defer f.Close()
	var throttle map[string][]ThrottleSample
	run.Resources, throttle, err = parseResources(f)
	if errors.Is(err, errMeasurement) {
		run.Meta.Completed, run.Meta.Reason, run.Resources = false, err.Error(), nil
		return run, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resources.csv: %w", err)
	}
	// k6 の CPU が無いと、k6 が律速になったエンドポイントを見分けられない。0 と読むと
	// 「律速でなかった」になるので、記録の漏れ (sampler に k6 を渡していない) として止める
	run.K6CPU = throttle[k6Container]
	if len(run.K6CPU) < 2 {
		return nil, fmt.Errorf("resources.csv: fewer than 2 throttling samples of the %s container (the sampler must record it)", k6Container)
	}

	return run, nil
}

// readDeliveryStats reports file and JSON decoding errors. Semantic issues are
// retained for deliveryStatus so the comparison can report their raw counts.
func readDeliveryStats(path string) (*DeliveryStats, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s DeliveryStats
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

func readOptionalText(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// k6Summary is k6's --summary-export JSON. A metric's values are numbers,
// except "thresholds" (an object) on the metrics that have thresholds.
type k6Summary struct {
	Metrics map[string]map[string]json.RawMessage `json:"metrics"`
}

// endpointMetrics are the sub-metrics every endpoint must have. k6 exports a
// sub-metric only when the scenario puts a threshold on it, so a missing one
// means the scenario forgot it; reading it as 0 would quietly turn the error
// rate guard off.
//
// Latency is read from the successful responses only, so that a side whose
// slow requests turned into fast errors does not look faster.
var endpointMetrics = []string{
	"http_req_duration{expected_response:true}",
	"http_reqs",
	"http_req_failed",
	"bench_rate_limited",
	"bench_timeouts",
	"bench_window_start_ms",
	"bench_window_end_ms",
}

// eventMetrics are the sub-metrics of an event endpoint: one whose scenario
// does not send requests but receives events (the streaming subscribers of
// --endpoints stream, #4456). Such an endpoint has bench_event_latency, and
// it is read from these instead of endpointMetrics: the latency of the events,
// the events received (as the requests) and the connections that failed. It
// also needs bench_event_fanout{endpoint:<it>,source:<endpoint>}: each
// successful request of the source endpoint should produce that many events.
// The events that did not arrive (that number times the source's successful
// requests, minus the events received) are added to the failures. It has no
// rate limits or timeouts, and dropped_iterations is optional (its executor
// keeps a fixed number of VUs and does not drop).
var eventMetrics = []string{
	"bench_event_latency",
	"bench_events",
	"bench_event_errors",
	"bench_window_start_ms",
	"bench_window_end_ms",
}

// droppedPrefix is the key of dropped_iterations of one scenario. k6 does not
// put the scenario's tags (endpoint) on dropped_iterations, so the scenarios
// are named after their endpoints and the metric is read by the scenario tag.
const droppedPrefix = "dropped_iterations{scenario:"

// endpoints returns the per-endpoint results and the dropped_iterations
// count of the whole run. It fails when no endpoint, or an endpoint without
// one of endpointMetrics or its scenario's dropped_iterations, is found.
func (s k6Summary) endpoints() (map[string]EndpointResult, int64, error) {
	found := map[string]map[string]map[string]float64{}
	droppedBy := map[string]int64{}
	type fanout struct {
		source string
		value  float64
	}
	fanouts := map[string]fanout{}
	for key, raw := range s.Metrics {
		if scenario, ok := strings.CutPrefix(key, droppedPrefix); ok && strings.HasSuffix(scenario, "}") {
			// 他のタグも付いた key は名前が "ping,x:y" のようになり、どのエンドポイントにも当たらない
			vals, err := numbers(raw)
			if err != nil {
				return nil, 0, fmt.Errorf("%s: %w", key, err)
			}
			droppedBy[strings.TrimSuffix(scenario, "}")] = int64(vals["count"])
			continue
		}
		metric, tags, ok := parseMetricKey(key)
		if !ok {
			continue
		}
		endpoint := tags["endpoint"]
		delete(tags, "endpoint")
		if metric == "bench_event_fanout" && len(tags) == 1 && tags["source"] != "" {
			vals, err := numbers(raw)
			if err != nil {
				return nil, 0, fmt.Errorf("%s: %w", key, err)
			}
			fanouts[endpoint] = fanout{source: tags["source"], value: vals["value"]}
			continue
		}
		name := metric
		switch {
		case len(tags) == 0:
		case len(tags) == 1 && tags["expected_response"] == "true":
			name = metric + "{expected_response:true}"
		default:
			continue
		}
		vals, err := numbers(raw)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", key, err)
		}
		if found[endpoint] == nil {
			found[endpoint] = map[string]map[string]float64{}
		}
		found[endpoint][name] = vals
	}
	if len(found) == 0 {
		return nil, 0, errors.New("no endpoint metrics")
	}
	out := make(map[string]EndpointResult, len(found))
	var eventEndpoints []string
	for endpoint, m := range found {
		if _, ok := m["bench_event_latency"]; ok {
			// 届かなかったイベントは source の結果から数えるので、HTTP のエンドポイントの後で読む
			eventEndpoints = append(eventEndpoints, endpoint)
			continue
		}
		for _, want := range endpointMetrics {
			if _, ok := m[want]; !ok {
				return nil, 0, fmt.Errorf("endpoint %s: %s{endpoint:%s} is missing (put a threshold on it)", endpoint, strings.SplitN(want, "{", 2)[0], endpoint)
			}
		}
		r := EndpointResult{
			Requests:    int64(m["http_reqs"]["count"]),
			Failed:      int64(m["http_req_failed"]["passes"]),
			RateLimited: int64(m["bench_rate_limited"]["count"]),
			Timeouts:    int64(m["bench_timeouts"]["count"]),
			Latency:     map[string]float64{},
		}
		for _, st := range latencyStats {
			v, ok := m["http_req_duration{expected_response:true}"][st]
			if !ok {
				return nil, 0, fmt.Errorf("endpoint %s: latency %s is missing (set summaryTrendStats)", endpoint, st)
			}
			r.Latency[st] = v
		}
		if r.Requests == 0 {
			return nil, 0, fmt.Errorf("endpoint %s: no requests", endpoint)
		}
		// 区間はシナリオが gauge に書く (scenarios.js の record)。k6 の CPU をこの区間で区切る
		start, okStart := m["bench_window_start_ms"]["value"]
		end, okEnd := m["bench_window_end_ms"]["value"]
		if !okStart || !okEnd || end <= start {
			return nil, 0, fmt.Errorf("endpoint %s: bench_window_start_ms / bench_window_end_ms do not give a window", endpoint)
		}
		r.WindowStartMs, r.WindowEndMs = int64(start), int64(end)
		dropped, ok := droppedBy[endpoint]
		if !ok {
			return nil, 0, fmt.Errorf("endpoint %s: %s%s} is missing (put a threshold on it)", endpoint, droppedPrefix, endpoint)
		}
		r.Dropped = dropped
		out[endpoint] = r
	}
	for endpoint := range fanouts {
		// 使われない fanout は、イベントのエンドポイントでないものに付いている (遅延の
		// threshold を書き忘れたなど)。黙って捨てない
		if _, ok := found[endpoint]["bench_event_latency"]; !ok {
			return nil, 0, fmt.Errorf("endpoint %s: bench_event_fanout is set but bench_event_latency{endpoint:%s} is missing", endpoint, endpoint)
		}
	}
	for _, endpoint := range eventEndpoints {
		f, ok := fanouts[endpoint]
		if !ok {
			return nil, 0, fmt.Errorf("endpoint %s: bench_event_fanout{endpoint:%s,source:...} is missing (put a threshold on it)", endpoint, endpoint)
		}
		src, ok := out[f.source]
		if !ok {
			return nil, 0, fmt.Errorf("endpoint %s: the source endpoint %s of bench_event_fanout has no results", endpoint, f.source)
		}
		if f.value <= 0 {
			return nil, 0, fmt.Errorf("endpoint %s: bench_event_fanout is %v, want more than 0", endpoint, f.value)
		}
		r, err := eventEndpoint(endpoint, found[endpoint])
		if err != nil {
			return nil, 0, err
		}
		// 受けるはずだった数より少なければ、その差は届かなかったイベント。失敗率の分母は
		// 受けるはずの数にする (受けた数を分母にすると、半分以上届かないと失敗が要求を上回る)。
		// 多い分は数えない。k6 が失敗と数えた投稿でもサーバーでは作られていて、イベントが
		// 配られることがあるため (その分だけ、届かなかった数が打ち消されうる)
		if expected := int64(f.value) * (src.Requests - src.Failed); expected > r.Requests {
			r.Failed += expected - r.Requests
			r.Requests = expected
		}
		r.Dropped = droppedBy[endpoint]
		out[endpoint] = r
	}
	dropped, err := numbers(s.Metrics["dropped_iterations"])
	if err != nil {
		return nil, 0, fmt.Errorf("dropped_iterations: %w", err)
	}
	return out, int64(dropped["count"]), nil
}

// eventEndpoint builds the result of an event endpoint (see eventMetrics).
func eventEndpoint(endpoint string, m map[string]map[string]float64) (EndpointResult, error) {
	for _, want := range eventMetrics {
		if _, ok := m[want]; !ok {
			return EndpointResult{}, fmt.Errorf("endpoint %s: %s{endpoint:%s} is missing (put a threshold on it)", endpoint, want, endpoint)
		}
	}
	r := EndpointResult{
		Requests: int64(m["bench_events"]["count"]),
		Failed:   int64(m["bench_event_errors"]["count"]),
		Latency:  map[string]float64{},
	}
	for _, st := range latencyStats {
		v, ok := m["bench_event_latency"][st]
		if !ok {
			return EndpointResult{}, fmt.Errorf("endpoint %s: event latency %s is missing (set summaryTrendStats)", endpoint, st)
		}
		r.Latency[st] = v
	}
	// 1 件も届かなければ遅延が測れない。0 件を速いと読まないよう、読めない入力にする
	if r.Requests == 0 {
		return EndpointResult{}, fmt.Errorf("endpoint %s: no events", endpoint)
	}
	start, okStart := m["bench_window_start_ms"]["value"]
	end, okEnd := m["bench_window_end_ms"]["value"]
	if !okStart || !okEnd || end <= start {
		return EndpointResult{}, fmt.Errorf("endpoint %s: bench_window_start_ms / bench_window_end_ms do not give a window", endpoint)
	}
	r.WindowStartMs, r.WindowEndMs = int64(start), int64(end)
	return r, nil
}

// numbers returns the numeric values of one metric, skipping "thresholds".
// A missing metric has no values (k6 leaves out the whole-run
// dropped_iterations when it is zero and no threshold names it).
func numbers(raw map[string]json.RawMessage) (map[string]float64, error) {
	out := make(map[string]float64, len(raw))
	for k, v := range raw {
		if k == "thresholds" {
			continue
		}
		var f float64
		if err := json.Unmarshal(v, &f); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = f
	}
	return out, nil
}

// parseMetricKey splits "metric{tag:value,...}" into the metric and its
// tags. Only keys with an endpoint tag are accepted.
func parseMetricKey(key string) (metric string, tags map[string]string, ok bool) {
	metric, rest, found := strings.Cut(key, "{")
	if !found || metric == "" || !strings.HasSuffix(rest, "}") {
		return "", nil, false
	}
	tags = map[string]string{}
	for _, kv := range strings.Split(strings.TrimSuffix(rest, "}"), ",") {
		k, v, found := strings.Cut(kv, ":")
		if !found || k == "" || v == "" || strings.ContainsAny(v, "{}") {
			return "", nil, false
		}
		tags[k] = v
	}
	if tags["endpoint"] == "" {
		return "", nil, false
	}
	return metric, tags, true
}

// resourceColumns are the columns of resources.csv, written by the sampler
// once a second per container. cpu_usage_usec is cpu.stat's usage_usec
// (cumulative); memory_peak is memory.peak; heap_inuse is empty except for
// the app. nr_periods, nr_throttled and throttled_usec are cpu.stat's
// cumulative throttling counters, empty when the cgroup has no cpu
// controller.
//
// memory.peak is the peak over the cgroup's lifetime, and it cannot be reset
// on the kernels the runners use, so every run must start from freshly
// created containers (the runner does down -v before each run).
var resourceColumns = []string{"t_ms", "container", "cpu_usage_usec", "memory_peak", "heap_inuse", "nr_periods", "nr_throttled", "throttled_usec"}

// parseResources turns the sampler's time series into one usage per
// container, and the throttling samples of each container that has them. It
// returns errMeasurement when a container's CPU time, its throttling
// counters or the clock goes backwards, which happens when the container
// restarted.
func parseResources(r io.Reader) (map[string]ResourceUsage, map[string][]ThrottleSample, error) {
	cr := csv.NewReader(r)
	header, err := cr.Read()
	if err != nil {
		return nil, nil, fmt.Errorf("header: %w", err)
	}
	if strings.Join(header, ",") != strings.Join(resourceColumns, ",") {
		return nil, nil, fmt.Errorf("header is %q, want %q", strings.Join(header, ","), strings.Join(resourceColumns, ","))
	}
	throttle := map[string][]ThrottleSample{}
	type span struct {
		firstT, lastT     int64
		firstCPU, lastCPU int64
		peak, heap        int64
		hasHeap           bool
	}
	spans := map[string]*span{}
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		// heap_inuse は app 以外では空。空は 0 ではなく「測っていない」として扱う
		hasHeap := rec[4] != ""
		nums := make([]int64, 0, 4)
		for _, col := range []int{0, 2, 3, 4} {
			if col == 4 && !hasHeap {
				nums = append(nums, 0)
				continue
			}
			n, err := strconv.ParseInt(rec[col], 10, 64)
			if err != nil {
				return nil, nil, fmt.Errorf("line %d: %s: %w", line, resourceColumns[col], err)
			}
			nums = append(nums, n)
		}
		t, cpu, peak, heap := nums[0], nums[1], nums[2], nums[3]
		ts, hasThrottle, err := parseThrottle(rec, line, t)
		if err != nil {
			return nil, nil, err
		}
		s := spans[rec[1]]
		if s == nil {
			s = &span{firstT: t, lastT: t, firstCPU: cpu, lastCPU: cpu}
			spans[rec[1]] = s
		}
		if t < s.lastT || cpu < s.lastCPU {
			return nil, nil, fmt.Errorf("%w: line %d: %s: time or cpu went backwards (restarted?)", errMeasurement, line, rec[1])
		}
		if hasThrottle {
			prev := throttle[rec[1]]
			if n := len(prev); n > 0 && (ts.Periods < prev[n-1].Periods || ts.Throttled < prev[n-1].Throttled) {
				return nil, nil, fmt.Errorf("%w: line %d: %s: throttling counters went backwards (restarted?)", errMeasurement, line, rec[1])
			}
			throttle[rec[1]] = append(prev, ts)
		}
		s.lastT, s.lastCPU = t, cpu
		s.peak = max(s.peak, peak)
		s.heap = max(s.heap, heap)
		s.hasHeap = s.hasHeap || hasHeap
	}
	out := make(map[string]ResourceUsage, len(spans))
	for name, s := range spans {
		// 時刻の違う 2 点が無いと区間が無く、CPU 使用率が出せない
		if s.lastT == s.firstT {
			return nil, nil, fmt.Errorf("%s: fewer than 2 samples", name)
		}
		cpuSec := float64(s.lastCPU-s.firstCPU) / 1e6
		wallSec := float64(s.lastT-s.firstT) / 1e3
		out[name] = ResourceUsage{
			CPUSeconds:        cpuSec,
			CPUPercent:        cpuSec / wallSec * 100,
			MemoryPeakBytes:   s.peak,
			HeapInuseMaxBytes: s.heap,
			HasHeap:           s.hasHeap,
		}
	}
	if len(out) == 0 {
		return nil, nil, errors.New("no samples")
	}
	return out, throttle, nil
}

// parseThrottle reads the throttling columns of one row. All three empty
// means the cgroup had no cpu controller (not measured); only some empty is
// a broken row.
func parseThrottle(rec []string, line int, t int64) (ThrottleSample, bool, error) {
	cols := rec[5:8]
	if cols[0] == "" && cols[1] == "" && cols[2] == "" {
		return ThrottleSample{}, false, nil
	}
	var nums [3]int64
	for i, v := range cols {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return ThrottleSample{}, false, fmt.Errorf("line %d: %s: %w", line, resourceColumns[5+i], err)
		}
		nums[i] = n
	}
	return ThrottleSample{TimeMs: t, Periods: nums[0], Throttled: nums[1]}, true, nil
}
