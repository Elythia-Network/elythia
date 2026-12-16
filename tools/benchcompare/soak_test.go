package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memoryCSV is memory.csv of a run whose anon memory starts at startMiB and
// grows by mibPerHour, sampled every 10 seconds for n rows. memory.current
// grows faster (by the page cache) so that reading the wrong column shows.
func memoryCSV(n int, startMiB, mibPerHour float64) string {
	return memoryCSVFunc(n, func(hours float64) float64 { return startMiB + mibPerHour*hours })
}

// memoryCSVFunc is memoryCSV with the anon memory in MiB given by anonMiB of
// the hours since the start.
func memoryCSVFunc(n int, anonMiB func(hours float64) float64) string {
	var b strings.Builder
	b.WriteString("t_ms,memory_current,anon\n")
	for i := range n {
		tMs := int64(1_900_000_000_000) + int64(i)*10_000
		hours := float64(i) * 10 / 3600
		anon := anonMiB(hours) * (1 << 20)
		cache := (100 + 200*hours) * (1 << 20)
		fmt.Fprintf(&b, "%d,%d,%d\n", tMs, int64(anon+cache), int64(anon))
	}
	return b.String()
}

// 匿名メモリの伸び (終わりの 1 割の平均 − 始めの 1 割の平均) と、直線の傾き (#4457)。
func TestSoakGrowth(t *testing.T) {
	// 1 時間 (361 行) で 60 MiB 伸びる
	samples, err := readMemory(writeTemp(t, memoryCSV(361, 100, 60)))
	require.NoError(t, err)
	growth, slope := soakGrowth(samples)
	assert.InDelta(t, 60, slope, 0.01)
	// 始めの 360 秒 (1 割。5 分より長い) を外した残り 325 行 (36〜360 行目) で、始めと終わりの
	// 32 行の平均の差。各平均は 51.5 行目と 344.5 行目のところで、間は 2930 秒
	assert.InDelta(t, 60*2930.0/3600, growth, 0.05)

	// 始めの 3 分で 50 MiB 増えて、あとは横ばい。立ち上がりはリークに数えない
	samples, err = readMemory(writeTemp(t, memoryCSVFunc(361, func(h float64) float64 { return 100 + 50*min(h, 0.05)/0.05 })))
	require.NoError(t, err)
	growth, slope = soakGrowth(samples)
	assert.InDelta(t, 0, growth, 1e-6)
	assert.InDelta(t, 0, slope, 1e-6)

	// 伸びなければ 0
	samples, err = readMemory(writeTemp(t, memoryCSV(30, 100, 0)))
	require.NoError(t, err)
	growth, slope = soakGrowth(samples)
	assert.InDelta(t, 0, growth, 1e-6)
	assert.InDelta(t, 0, slope, 1e-6)

	// 5 分より短い回 (smoke) では、外すのは半分まで。290 秒の回なら 145 秒を外し、残り 15 行の
	// 始め (150 秒) と終わり (290 秒) の差を見る
	samples, err = readMemory(writeTemp(t, memoryCSV(30, 100, 60)))
	require.NoError(t, err)
	growth, _ = soakGrowth(samples)
	assert.InDelta(t, 60*140.0/3600, growth, 1e-6)

	// 30 分の回で、始めの 4 分で増えて横ばい。1 割 (3 分) より 5 分のほうが長いので、5 分を外す
	samples, err = readMemory(writeTemp(t, memoryCSVFunc(181, func(h float64) float64 { return 100 + 50*min(h, 4.0/60)/(4.0/60) })))
	require.NoError(t, err)
	growth, slope = soakGrowth(samples)
	assert.InDelta(t, 0, growth, 1e-6)
	assert.InDelta(t, 0, slope, 1e-6)
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory.csv")
	writeFile(t, path, content)
	return path
}

// memory.csv が無ければ nil、壊れていれば読めない入力にする (#4457)。
func TestReadMemory(t *testing.T) {
	got, err := readMemory(filepath.Join(t.TempDir(), "memory.csv"))
	require.NoError(t, err)
	assert.Nil(t, got)

	for name, tc := range map[string]struct{ content, want string }{
		"wrong header":   {"t,current,anon\n", "header is"},
		"too few rows":   {memoryCSV(19, 100, 0), "19 rows, want at least 20"},
		"not a number":   {memoryCSV(10, 100, 0) + "x,1,1\n", "line 12: t_ms"},
		"time backwards": {memoryCSV(10, 100, 0) + "1,1,1\n", "line 12: time did not move forward"},
		"empty":          {"", "header"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readMemory(writeTemp(t, tc.content))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// 長く流した回どうしで伸びを比べる。一部の回にしか無ければ比較全体を止める (#4457)。
func TestCompare_Soak(t *testing.T) {
	soak := func(base, head float64) func(Side, int) fakeRun {
		return func(s Side, r int) fakeRun {
			run := okRun(s, r, 10)
			run.memory = memoryCSV(361, 100, base)
			if s == SideHead {
				run.memory = memoryCSV(361, 100, head)
			}
			return run
		}
	}
	c := compareDir(t, writeResults(t, pair(2, soak(200, 5))...))
	require.True(t, c.Valid, c.Problems)
	slope := measure(t, c.Soak, "soak_anon_slope_mib_per_hour")
	assert.Equal(t, VerdictDifferent, slope.Verdict)
	require.NotNil(t, slope.Better)
	assert.True(t, *slope.Better)
	assert.Equal(t, VerdictDifferent, measure(t, c.Soak, "soak_anon_growth_mib").Verdict)
	assert.Nil(t, slope.DeltaPercent, "the growth can be near 0 or negative, so no percentage")
	assert.Nil(t, slope.BaseOverHead)

	// 8 MiB/時 に届かない差は、差にしない
	assert.Equal(t, VerdictSame, measure(t, compareDir(t, writeResults(t, pair(2, soak(6, 0))...)).Soak, "soak_anon_slope_mib_per_hour").Verdict)

	// 長く流さない回には何も出さない
	assert.Empty(t, compareDir(t, writeResults(t, pair(2, func(s Side, r int) fakeRun { return okRun(s, r, 10) })...)).Soak)

	c = compareDir(t, writeResults(t, pair(2, func(s Side, r int) fakeRun {
		run := soak(1, 1)(s, r)
		if s == SideBase && r == 2 {
			run.memory = ""
		}
		return run
	})...))
	assert.False(t, c.Valid)
	assert.Contains(t, strings.Join(c.Problems, "\n"), "memory.csv is in 3 of 4 completed runs")
}

// report に「長く流したときのメモリ」の表を出す (#4457)。
func TestRun_SoakReport(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := writeLabeledResults(t, pair(2, func(s Side, r int) fakeRun {
		run := okRun(s, r, 10)
		run.memory = memoryCSV(361, 100, 0)
		if s == SideHead {
			run.memory = memoryCSV(361, 100, 60)
		}
		return run
	})...)
	require.NoError(t, run([]string{"-dir", dir}, &stdout, &stderr))
	assert.Contains(t, stdout.String(), "## 長く流したときのメモリ")
	assert.Contains(t, stdout.String(), "| 匿名メモリの傾き (MiB/時) | 0.0 [0.0, 0.0] | 60.0 [60.0, 60.0] | n/a | 差あり (本家が良い) |")

	stdout.Reset()
	require.NoError(t, run([]string{"-dir", writeResults(t, pair(2, func(s Side, r int) fakeRun { return okRun(s, r, 10) })...)}, &stdout, &stderr))
	assert.NotContains(t, stdout.String(), "## 長く流したときのメモリ")
}
