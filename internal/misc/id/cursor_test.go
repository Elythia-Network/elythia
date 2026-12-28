package id

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testCursorGen is the generator of the default id method.
var testCursorGen = newAIDX()

// A date splits the IDs of every method at that date (#4643). With the cutoff
// of another method, one side is empty and the other is not narrowed.
func TestNormalizeCursor_DatesSplitTheIDsOfEveryMethod(t *testing.T) {
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ms := at.UnixMilli()
	for _, method := range []string{"aid", "aidx", "meid", "meidg", "ulid", "objectid"} {
		t.Run(method, func(t *testing.T) {
			gen, err := NewGenerator(method)
			require.NoError(t, err)
			for _, normalize := range []CursorNormalizer{NormalizeCursor, NormalizeCursorIDFirst} {
				since, until, ok := normalize(gen, "", "", &ms, &ms)
				require.True(t, ok)
				assert.Equal(t, since, until)
				for _, d := range []time.Duration{time.Second, time.Hour, 100 * 24 * time.Hour} {
					assert.Less(t, gen.Generate(at.Add(-d)), until, "%s before", d)
					assert.Greater(t, gen.Generate(at.Add(d)), since, "%s after", d)
				}
				// aid の接尾辞は 00 になりうるので、等しい場合がある。
				assert.GreaterOrEqual(t, gen.Generate(at), since, "an ID of the same instant is not before it")
			}
		})
	}
}

// MinID keeps the shape of the method, so ParseTime reads it back, and clamps
// a time the method cannot write.
func TestMinID(t *testing.T) {
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	want := map[string]string{
		"aid":      "avashhc000",
		"aidx":     "avashhc000000000",
		"meid":     "81a2bc859200000000000000",
		"meidg":    "g1a2bc859200000000000000",
		"objectid": "6b324f400000000000000000",
		"ulid":     "01MAY8B4G00000000000000000",
	}
	for method, id := range want {
		t.Run(method, func(t *testing.T) {
			gen, err := NewGenerator(method)
			require.NoError(t, err)
			assert.Equal(t, id, gen.MinID(at))
			assert.Len(t, gen.Generate(at), len(id))
			parsed, err := gen.ParseTime(gen.MinID(at))
			require.NoError(t, err)
			assert.True(t, parsed.Equal(at))
			far := gen.MinID(time.Date(200000, 1, 1, 0, 0, 0, 0, time.UTC))
			assert.Len(t, far, len(id))
			assert.Greater(t, far, gen.MinID(at))
		})
	}
	assert.Equal(t, "zzzzzzzz00000000", testCursorGen.MinID(time.UnixMilli(time2000+testAIDMaxOffsetMillis+1)))
}

func TestNormalizeCursor_BothEmptyReturnsEmpty(t *testing.T) {
	s, u, ok := NormalizeCursor(testCursorGen, "", "", nil, nil)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.Empty(t, s)
	assert.Empty(t, u)
}

func TestNormalizeCursor_SinceIDPassesThrough(t *testing.T) {
	s, u, ok := NormalizeCursor(testCursorGen, "abc123def456", "", nil, nil)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.Equal(t, "abc123def456", s)
	assert.Empty(t, u)
}

func TestNormalizeCursor_UntilIDPassesThrough(t *testing.T) {
	s, u, ok := NormalizeCursor(testCursorGen, "", "xyz789", nil, nil)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.Empty(t, s)
	assert.Equal(t, "xyz789", u)
}

func TestNormalizeCursor_SinceDateConvertedToAidxPrefix(t *testing.T) {
	// 2026-05-22T00:00:00Z (= 既知の Unix ms)。その時刻の最小の ID になる。
	dateMs := int64(1779744000000)
	s, u, ok := NormalizeCursor(testCursorGen, "", "", &dateMs, nil)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.NotEmpty(t, s, "sinceDate を渡したら sinceID が aidx prefix に変換される")
	assert.Len(t, s, 16, "aidx prefix は 16 文字")
	assert.Empty(t, u)
}

func TestNormalizeCursor_UntilDateConvertedToAidxPrefix(t *testing.T) {
	dateMs := int64(1779744000000)
	s, u, ok := NormalizeCursor(testCursorGen, "", "", nil, &dateMs)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.Empty(t, s)
	assert.NotEmpty(t, u)
	assert.Len(t, u, 16)
}

func TestNormalizeCursor_SinceIDOverridesSinceDate(t *testing.T) {
	// upstream 仕様: sinceID が指定されていれば sinceDate は無視。
	dateMs := int64(1779744000000)
	s, _, ok := NormalizeCursor(testCursorGen, "explicit-id", "", &dateMs, nil)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.Equal(t, "explicit-id", s, "sinceID 優先、sinceDate は ignore")
}

func TestNormalizeCursor_BothDatesProduceDifferentPrefixes(t *testing.T) {
	since := int64(1779744000000) // 2026-05-22T00:00:00Z
	until := int64(1779830400000) // 2026-05-23T00:00:00Z (+24h)
	s, u, ok := NormalizeCursor(testCursorGen, "", "", &since, &until)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.NotEmpty(t, s)
	assert.NotEmpty(t, u)
	assert.NotEqual(t, s, u, "異なる timestamp は異なる prefix を生成")
}

func TestNormalizeCursor_AidxPrefixSuffixIsZero(t *testing.T) {
	// MinID の仕様: 後半 8 文字は "00000000" で揃う (= 最小 ID
	// prefix で `id > prefix` の SQL で同 msec の全 ID を含む)。
	dateMs := int64(1779744000000)
	s, _, ok := NormalizeCursor(testCursorGen, "", "", &dateMs, nil)
	assert.True(t, ok, "列に入るカーソルを弾いている")
	assert.Equal(t, "00000000", s[8:], "aidx prefix 後半 8 文字は counter 最小値")
}

// **NUL を含むカーソルは ok=false (#3025)。** そのまま `id < ?` の bind
// parameter に載せると PostgreSQL がその時点で落とす (本番の pgx extended
// protocol で SQLSTATE 22021) ので、認証済みの一般利用者がパラメータ 1 文字で
// 500 を起こせていた。
func TestNormalizeCursor_RejectsUnstorableCursor(t *testing.T) {
	for _, tt := range []struct {
		name    string
		sinceID string
		untilID string
	}{
		{"sinceId に NUL", "a\x00b", ""},
		{"untilId に NUL", "", "a\x00b"},
		{"両方に NUL", "\x00", "\x00"},
		{"NUL だけ", "\x00", ""},
		{"末尾の NUL", "abc\x00", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, u, ok := NormalizeCursor(testCursorGen, tt.sinceID, tt.untilID, nil, nil)
			assert.False(t, ok, "列に入らないカーソルを通している (SELECT がそこで落ちる)")
			// **返す値も空にする。** ok を無視した呼び出し側が NUL を DB へ
			// 渡さないようにするための保険で、「先頭から返してよい」ではない。
			assert.Empty(t, s)
			assert.Empty(t, u)
		})
	}
}

// date から作った prefix は NUL を含みようがないので、date 経路は落とさない。
func TestNormalizeCursor_DateCursorStaysStorable(t *testing.T) {
	dateMs := int64(1779744000000)
	s, u, ok := NormalizeCursor(testCursorGen, "", "", &dateMs, &dateMs)
	assert.True(t, ok)
	assert.NotEmpty(t, s)
	assert.NotEmpty(t, u)
}

// 本家は sinceDate / untilDate を真偽値として見るので、0 (JSON の -0 も int64 では
// 0) は指定なしと同じ。時刻 0 のカーソルにすると untilDate: 0 が空の一覧になる。
func TestNormalizeCursor_ZeroDateIsAbsent(t *testing.T) {
	zero := int64(0)
	s, u, ok := NormalizeCursor(testCursorGen, "", "", &zero, nil)
	assert.True(t, ok)
	assert.Empty(t, s, "sinceDate: 0 must not become a cursor")
	assert.Empty(t, u)

	s, u, ok = NormalizeCursor(testCursorGen, "", "", nil, &zero)
	assert.True(t, ok)
	assert.Empty(t, s)
	assert.Empty(t, u, "untilDate: 0 must not become a cursor")

	// 負の日付は真なので、本家と同じくカーソルにする
	neg := int64(-1)
	s, u, ok = NormalizeCursor(testCursorGen, "", "", &neg, &neg)
	assert.True(t, ok)
	assert.NotEmpty(t, s)
	assert.NotEmpty(t, u)
}

func TestNormalizeCursorIDFirst(t *testing.T) {
	dateMs := int64(1779744000000)
	zero := int64(0)
	datePrefix := testCursorGen.MinID(time.UnixMilli(dateMs))
	tests := []struct {
		name                 string
		sinceID, untilID     string
		sinceDate, untilDate *int64
		wantSince, wantUntil string
		wantOK               bool
	}{
		{name: "sinceId drops untilDate", sinceID: "abc", untilDate: &dateMs, wantSince: "abc", wantOK: true},
		{name: "untilId drops sinceDate", untilID: "xyz", sinceDate: &dateMs, wantUntil: "xyz", wantOK: true},
		{name: "sinceId drops sinceDate", sinceID: "abc", sinceDate: &dateMs, wantSince: "abc", wantOK: true},
		{name: "both ids drop both dates", sinceID: "abc", untilID: "xyz", sinceDate: &dateMs, untilDate: &dateMs, wantSince: "abc", wantUntil: "xyz", wantOK: true},
		{name: "dates only become cursors", sinceDate: &dateMs, untilDate: &dateMs, wantSince: datePrefix, wantUntil: datePrefix, wantOK: true},
		{name: "untilDate only", untilDate: &dateMs, wantUntil: datePrefix, wantOK: true},
		{name: "zero date is absent", sinceDate: &zero, untilDate: &zero, wantOK: true},
		{name: "nothing", wantOK: true},
		{name: "unstorable id is rejected", sinceID: "a\x00b", untilDate: &dateMs, wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, u, ok := NormalizeCursorIDFirst(testCursorGen, tt.sinceID, tt.untilID, tt.sinceDate, tt.untilDate)
			assert.Equal(t, tt.wantOK, ok)
			if !tt.wantOK {
				return
			}
			assert.Equal(t, tt.wantSince, s)
			assert.Equal(t, tt.wantUntil, u)
			// ID が無いときは NormalizeCursor と同じ結果になる。
			if tt.sinceID == "" && tt.untilID == "" {
				ns, nu, nok := NormalizeCursor(testCursorGen, tt.sinceID, tt.untilID, tt.sinceDate, tt.untilDate)
				assert.Equal(t, []any{ns, nu, nok}, []any{s, u, ok})
			}
		})
	}
}
