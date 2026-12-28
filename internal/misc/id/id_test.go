package id

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testAIDMaxOffsetMillis int64 = 36*36*36*36*36*36*36*36 - 1

var testAIDEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func TestGenerators_ClampUpperTimestampWithoutChangingFormat(t *testing.T) {
	tests := []struct {
		method string
		max    time.Time
		step   time.Duration
		length int
		prefix string
	}{
		{"aid", testAIDEpoch.Add(time.Duration(testAIDMaxOffsetMillis) * time.Millisecond), time.Millisecond, 10, "zzzzzzzz"},
		{"aidx", testAIDEpoch.Add(time.Duration(testAIDMaxOffsetMillis) * time.Millisecond), time.Millisecond, 16, "zzzzzzzz"},
		{"meid", time.UnixMilli((1 << 47) - 1), time.Millisecond, 24, "ffffffffffff"},
		{"meidg", time.UnixMilli((1 << 44) - 1), time.Millisecond, 24, "gfffffffffff"},
		{"objectid", time.Unix((1<<32)-1, 0), time.Second, 24, "ffffffff"},
		{"ulid", time.UnixMilli((1 << 48) - 1), time.Millisecond, 26, "7ZZZZZZZZZ"},
	}
	for _, tc := range tests {
		t.Run(tc.method, func(t *testing.T) {
			generator, err := NewGenerator(tc.method)
			require.NoError(t, err)
			inside := generator.Generate(tc.max.Add(-tc.step))
			atMax := generator.Generate(tc.max)
			var beyond string
			require.NotPanics(t, func() { beyond = generator.Generate(tc.max.Add(tc.step)) })
			assert.Len(t, beyond, tc.length)
			assert.Less(t, inside[:len(tc.prefix)], tc.prefix)
			assert.Equal(t, tc.prefix, atMax[:len(tc.prefix)])
			assert.Equal(t, tc.prefix, beyond[:len(tc.prefix)])
			parsed, err := generator.ParseTime(beyond)
			require.NoError(t, err)
			assert.Equal(t, tc.max.UTC(), parsed.UTC())
		})
	}
}

func TestGenerators_ClampLowerTimestampWithoutChangingFormat(t *testing.T) {
	tests := []struct {
		method string
		min    time.Time
		step   time.Duration
		length int
		prefix string
	}{
		{"aid", testAIDEpoch, time.Millisecond, 10, "00000000"},
		{"aidx", testAIDEpoch, time.Millisecond, 16, "00000000"},
		{"meid", time.UnixMilli(-(1 << 47)), time.Millisecond, 24, "000000000000"},
		{"meidg", time.UnixMilli(0), time.Millisecond, 24, "g00000000000"},
		{"objectid", time.Unix(0, 0), time.Second, 24, "00000000"},
		{"ulid", time.UnixMilli(0), time.Millisecond, 26, "0000000000"},
	}
	for _, tc := range tests {
		t.Run(tc.method, func(t *testing.T) {
			generator, err := NewGenerator(tc.method)
			require.NoError(t, err)
			atMin := generator.Generate(tc.min)
			inside := generator.Generate(tc.min.Add(tc.step))
			var before string
			require.NotPanics(t, func() { before = generator.Generate(tc.min.Add(-tc.step)) })
			assert.Len(t, before, tc.length)
			assert.Equal(t, tc.prefix, atMin[:len(tc.prefix)])
			assert.Equal(t, tc.prefix, before[:len(tc.prefix)])
			assert.Greater(t, inside[:len(tc.prefix)], tc.prefix)
			parsed, err := generator.ParseTime(before)
			require.NoError(t, err)
			assert.Equal(t, tc.min.UTC(), parsed.UTC())
		})
	}
}

func TestNewGenerator(t *testing.T) {
	methods := []string{"aid", "aidx", "meid", "meidg", "objectid", "ulid"}
	for _, m := range methods {
		t.Run(m, func(t *testing.T) {
			g, err := NewGenerator(m)
			require.NoError(t, err)
			assert.NotNil(t, g)
		})
	}

	t.Run("unknown method", func(t *testing.T) {
		_, err := NewGenerator("invalid")
		require.ErrorContains(t, err, `"invalid"`)
		assert.ErrorContains(t, err, "meidg")
	})
}

func TestAID_GenerateAndParse(t *testing.T) {
	g, _ := NewGenerator("aid")
	now := time.Now()

	id := g.Generate(now)
	assert.Len(t, id, 10)

	parsed, err := g.ParseTime(id)
	require.NoError(t, err)
	assert.WithinDuration(t, now, parsed, time.Millisecond)
}

func TestAID_Uniqueness(t *testing.T) {
	g, _ := NewGenerator("aid")
	now := time.Now()
	seen := make(map[string]bool)

	for i := 0; i < 100; i++ {
		id := g.Generate(now)
		assert.False(t, seen[id], "duplicate ID: %s", id)
		seen[id] = true
	}
}

func TestAIDX_GenerateAndParse(t *testing.T) {
	g, _ := NewGenerator("aidx")
	now := time.Now()

	id := g.Generate(now)
	assert.Len(t, id, 16)

	parsed, err := g.ParseTime(id)
	require.NoError(t, err)
	assert.WithinDuration(t, now, parsed, time.Millisecond)
}

func TestAIDX_Uniqueness(t *testing.T) {
	g, _ := NewGenerator("aidx")
	now := time.Now()
	seen := make(map[string]bool)

	for i := 0; i < 100; i++ {
		id := g.Generate(now)
		assert.False(t, seen[id], "duplicate ID: %s", id)
		seen[id] = true
	}
}

func TestMEID_GenerateAndParse(t *testing.T) {
	g, _ := NewGenerator("meid")
	now := time.Now()

	id := g.Generate(now)
	assert.Len(t, id, 24)

	parsed, err := g.ParseTime(id)
	require.NoError(t, err)
	assert.WithinDuration(t, now, parsed, time.Millisecond)
}

// The id must match upstream meidgRegExp, and one made by upstream genMeidg
// must give its time back.
func TestMEIDG_UpstreamFormat(t *testing.T) {
	g, err := NewGenerator("MEIDG")
	require.NoError(t, err)
	at := time.Date(2026, 1, 2, 3, 4, 5, 678*int(time.Millisecond), time.UTC)

	got := g.Generate(at)
	assert.Regexp(t, `^g[0-9a-f]{23}$`, got)
	// 'g' + (1767323045678).toString(16).padStart(11, '0')。今の時刻はちょうど11桁
	assert.Equal(t, "g19b7ca98f2e", got[:12])
	assert.NotEqual(t, got, g.Generate(at))

	parsed, err := g.ParseTime("g19b7ca98f2e0123456789ab")
	require.NoError(t, err)
	assert.Equal(t, at, parsed.UTC())
}

func TestObjectID_GenerateAndParse(t *testing.T) {
	g, _ := NewGenerator("objectid")
	now := time.Now()

	id := g.Generate(now)
	assert.Len(t, id, 24)

	parsed, err := g.ParseTime(id)
	require.NoError(t, err)
	// ObjectID uses seconds precision
	assert.WithinDuration(t, now, parsed, time.Second)
}

func TestULID_GenerateAndParse(t *testing.T) {
	g, _ := NewGenerator("ulid")
	now := time.Now()

	id := g.Generate(now)
	assert.Len(t, id, 26)

	parsed, err := g.ParseTime(id)
	require.NoError(t, err)
	assert.WithinDuration(t, now, parsed, time.Millisecond)
}

func TestULID_Monotonic(t *testing.T) {
	g, _ := NewGenerator("ulid")
	now := time.Now()

	id1 := g.Generate(now)
	id2 := g.Generate(now)
	// 同一時刻でもID値は単調増加する
	assert.True(t, id2 > id1, "ULID should be monotonically increasing")
}

// issue #388: 自前実装では下位5bit truncationにより1/32の確率で単調性が
// 破れたflakyバグがあった。oklog/ulid の80bit monotonic entropyに置き換
// えた後は1000回連続で単調性が保たれることを検証する。
func TestULID_MonotonicStress(t *testing.T) {
	g, _ := NewGenerator("ulid")
	now := time.Now()
	prev := g.Generate(now)
	for i := 0; i < 1000; i++ {
		cur := g.Generate(now)
		require.Greater(t, cur, prev, "monotonic broken at iteration %d: prev=%s cur=%s", i, prev, cur)
		prev = cur
	}
}

// One generator is shared by every handler and worker, so concurrent Generate
// calls must neither panic nor return the same ID (#4642).
//
// 全 worker で同じ時刻の列を使うのは、ulid では同じ ms の経路 (直前の値に乱数の
// 増分を足す) と、新しい ms の経路 (80bit を読み直す) の両方を並行に通すため。aid は 1ms に 1296 通りしか無く、
// この量では時刻が同じだと必ず重なるので、重複は見ない。
func TestGenerators_ConcurrentUse(t *testing.T) {
	const workers, perWorker = 16, 2000
	base := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	for _, method := range []string{"aid", "aidx", "meid", "meidg", "ulid", "objectid"} {
		t.Run(method, func(t *testing.T) {
			g, err := NewGenerator(method)
			require.NoError(t, err)
			ids := make([][]string, workers)
			panics := make([]any, workers)
			var wg sync.WaitGroup
			for w := range workers {
				wg.Go(func() {
					defer func() { panics[w] = recover() }()
					for i := range perWorker {
						ids[w] = append(ids[w], g.Generate(base.Add(time.Duration(i/100)*time.Millisecond)))
					}
				})
			}
			wg.Wait()
			for _, p := range panics {
				require.Nil(t, p, "Generate must not panic")
			}
			all := slices.Concat(ids...)
			require.Len(t, all, workers*perWorker)
			// 壊れた生成器は、並行の呼び出しが終わった後も戻らない。
			require.NotPanics(t, func() { g.Generate(base.Add(time.Hour)) })
			if method == "aid" {
				return
			}
			slices.Sort(all)
			assert.Len(t, slices.Compact(all), workers*perWorker, "IDs must be unique")
		})
	}
}

// upstream Misskey #17310 (= 2026.5.0 fix) は自前 parser が一般 base32 を使って
// いて Crockford 専用の W/X/Y/Z (値 24-31) を誤って parse する bug を修正したが、
// mk-go は oklog/ulid/v2 に委譲しており仕様準拠の Crockford parser を持つため
// 同 bug は構造的に発生しない。regression guard として W/X/Y/Z を含む ULID を
// 直接 parse して timestamp が抽出できることを確認する
// (= triage #1005 / upstream #17310 close)。
func TestULID_CrockfordWXYZ(t *testing.T) {
	g, _ := NewGenerator("ulid")
	tests := []struct {
		name string
		id   string
	}{
		// W/X/Y/Z を randomness 部 (= 後半 16 char) に含む 26 文字 ULID。
		// timestamp 部は適当な値で良い (Crockford 0-9A-HJKMNP-TV-Z)。
		{"contains_W", "01HZWWWWWWWWWWWWWWWWWWWWWW"},
		{"contains_X", "01HZXXXXXXXXXXXXXXXXXXXXXX"},
		{"contains_Y", "01HZYYYYYYYYYYYYYYYYYYYYYY"},
		{"contains_Z", "01HZZZZZZZZZZZZZZZZZZZZZZZ"},
		// 全 boundary 値が混在するケース
		{"mixed_high_chars", "01HGWXYZWXYZWXYZWXYZWXYZWX"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := g.ParseTime(tc.id)
			require.NoError(t, err, "Crockford W/X/Y/Z must parse without error (upstream #17310 regression)")
		})
	}

	// 決定値 check: 既知 timestamp で gen が encode した ULID の randomness 部を
	// W/X/Y/Z で書き換えて parse 結果が元 timestamp と一致することを確認する。
	// timestamp を保ったまま W/X/Y/Z (Crockford 値 24-31) が含まれても誤った
	// shift / mask が起きていないことを実証する。
	t.Run("roundtrip_with_high_chars", func(t *testing.T) {
		known := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
		template := g.Generate(known)
		require.Len(t, template, 26)
		// 最初 10 char (= timestamp) は gen の output をそのまま使い、後半
		// 16 char (= randomness) を W/X/Y/Z 混在に置換。
		crafted := template[:10] + "WXYZWXYZWXYZWXYZ"
		parsed, err := g.ParseTime(crafted)
		require.NoError(t, err)
		assert.WithinDuration(t, known, parsed, time.Millisecond,
			"timestamp must roundtrip exactly when randomness contains W/X/Y/Z")
	})
}

func TestParseTime_InvalidInput(t *testing.T) {
	methods := []string{"aid", "aidx", "meid", "meidg", "objectid", "ulid"}
	for _, m := range methods {
		t.Run(m+"_too_short", func(t *testing.T) {
			g, _ := NewGenerator(m)
			_, err := g.ParseTime("x")
			assert.Error(t, err)
		})
	}
}

func TestParseTime_InvalidChars(t *testing.T) {
	tests := []struct {
		method string
		id     string
	}{
		// 長さは足りるがParseIntが失敗する文字を含む
		{"aid", "!!!!!!!!00"},        // base36に!は無効
		{"aidx", "!!!!!!!!00000000"}, // base36に!は無効
		{"meid", "ZZZZZZZZZZZZ000000000000"},
		{"meidg", "gZZZZZZZZZZZ000000000000"},
		{"meidg", "8018c251a4000123456789ab"}, // 先頭がgでない (meid)
		{"objectid", "ZZZZZZZZ0000000000000000"},
		{"ulid", "&&&&&&&&&&0000000000000000"},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			g, _ := NewGenerator(tt.method)
			_, err := g.ParseTime(tt.id)
			assert.Error(t, err)
		})
	}
}

func TestGenerators_Ordering(t *testing.T) {
	// ObjectIDは秒精度のため、このテストでは除外
	methods := []string{"aid", "aidx", "meid", "meidg", "ulid"}
	for _, m := range methods {
		t.Run(m, func(t *testing.T) {
			g, _ := NewGenerator(m)
			t1 := time.Now()
			id1 := g.Generate(t1)

			time.Sleep(2 * time.Millisecond)

			t2 := time.Now()
			id2 := g.Generate(t2)

			// 後に生成されたIDは文字列比較で大きい
			assert.True(t, id2 > id1, "later ID should be lexicographically greater")
		})
	}
}

func TestObjectID_Ordering(t *testing.T) {
	g, _ := NewGenerator("objectid")
	t1 := time.Now()
	id1 := g.Generate(t1)

	// ObjectIDは秒精度なので1秒以上空ける
	t2 := t1.Add(2 * time.Second)
	id2 := g.Generate(t2)

	assert.True(t, id2 > id1, "later ObjectID should be lexicographically greater")
}
