package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// MemorySample is one row of memory.csv: the app's memory.current and anon
// at a time, recorded every 10 seconds during a long run (run.sh --soak,
// #4457).
type MemorySample struct {
	TimeMs  int64
	Current int64
	Anon    int64
}

// memoryColumns is the header of memory.csv.
var memoryColumns = []string{"t_ms", "memory_current", "anon"}

// minMemorySamples is the fewest rows of memory.csv that give a start, an
// end and a slope: up to half of the rows are left out as the warm-up, and a
// tenth of the rest at each end needs at least 10 rows left.
const minMemorySamples = 20

// readMemory reads memory.csv. It returns nil when the run has none (every
// run that is not a long one).
func readMemory(path string) ([]MemorySample, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cr := csv.NewReader(f)
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	if strings.Join(header, ",") != strings.Join(memoryColumns, ",") {
		return nil, fmt.Errorf("header is %q, want %q", strings.Join(header, ","), strings.Join(memoryColumns, ","))
	}
	var out []MemorySample
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		var v [3]int64
		for i := range v {
			if v[i], err = strconv.ParseInt(rec[i], 10, 64); err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", line, memoryColumns[i], err)
			}
		}
		if n := len(out); n > 0 && v[0] <= out[n-1].TimeMs {
			return nil, fmt.Errorf("line %d: time did not move forward", line)
		}
		out = append(out, MemorySample{TimeMs: v[0], Current: v[1], Anon: v[2]})
	}
	if len(out) < minMemorySamples {
		return nil, fmt.Errorf("%d rows, want at least %d", len(out), minMemorySamples)
	}
	return out, nil
}

// soakSettleMs is how much of the start of a long run is left out of the
// growth: the warm-up in which the heap and the caches fill up once.
const soakSettleMs = 5 * 60 * 1000

// soakGrowth returns how much the anon memory grew over a long run, in MiB,
// after the warm-up: the mean of the last tenth of the samples minus the mean
// of the first tenth, and the least-squares slope over the samples, in MiB
// per hour. The warm-up left out is the first tenth of the run or its first
// five minutes, whichever is longer, but at most half of it.
//
// 端の 1 点どうしで比べると、GC の山や谷の 1 回で値が決まる。始めと終わりの 1 割ずつの
// 平均と、引いた直線の傾きの両方を出す。始めの区間を外すのは、計測の前のウォームアップが
// 5 秒しかなく、始めの数分は heap の広がり (V8 の JIT、Go の GC の目標) やキャッシュが埋まる
// 途中で、「最初に一度増えて横ばい」がリークと同じ数字になるため。匿名メモリで見るのは、
// memory.current はページキャッシュを含み、DB のファイルを読むだけで増えるため
func soakGrowth(samples []MemorySample) (growthMiB, slopeMiBPerHour float64) {
	span := samples[len(samples)-1].TimeMs - samples[0].TimeMs
	cutoff := samples[0].TimeMs + max(span/10, min(soakSettleMs, span/2))
	for len(samples) > 2 && samples[0].TimeMs < cutoff {
		samples = samples[1:]
	}
	n := len(samples)
	k := max(1, n/10)
	mean := func(s []MemorySample) float64 {
		var sum float64
		for _, x := range s {
			sum += float64(x.Anon)
		}
		return sum / float64(len(s)) / (1 << 20)
	}
	growthMiB = mean(samples[n-k:]) - mean(samples[:k])
	var sx, sy, sxx, sxy float64
	for _, x := range samples {
		h := float64(x.TimeMs-samples[0].TimeMs) / 3.6e6
		y := float64(x.Anon) / (1 << 20)
		sx += h
		sy += y
		sxx += h * h
		sxy += h * y
	}
	fn := float64(n)
	if d := fn*sxx - sx*sx; d != 0 {
		slopeMiBPerHour = (fn*sxy - sx*sy) / d
	}
	return growthMiB, slopeMiBPerHour
}

// compareSoak compares how the app's memory grew over a long run (#4457).
// Either every completed run has memory.csv or none does.
func compareSoak(c *Comparison, base, head []*Run) []Measure {
	all := append(append([]*Run{}, base...), head...)
	with := 0
	for _, r := range all {
		if r.Memory != nil {
			with++
		}
	}
	if with == 0 {
		return nil
	}
	if with != len(all) {
		c.problem("memory.csv is in %d of %d completed runs", with, len(all))
		return nil
	}
	pick := func(runs []*Run, slope bool) []float64 {
		vs := make([]float64, 0, len(runs))
		for _, r := range runs {
			g, s := soakGrowth(r.Memory)
			if slope {
				vs = append(vs, s)
			} else {
				vs = append(vs, g)
			}
		}
		return vs
	}
	out := []Measure{
		newMeasure("soak_anon_growth_mib", true, pick(base, false), pick(head, false)),
		newMeasure("soak_anon_slope_mib_per_hour", true, pick(base, true), pick(head, true)),
	}
	// 伸びと傾きは 0 の近くや負になるので、中央値どうしの比 (%) は向きが逆になったり意味の
	// ない大きさになったりする。差の % と比は出さない (判定は絶対差と幅で行う)
	for i := range out {
		out[i].DeltaPercent, out[i].BaseOverHead = nil, nil
	}
	return out
}
