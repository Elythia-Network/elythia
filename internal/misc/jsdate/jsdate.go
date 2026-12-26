// Package jsdate reproduces the range of a JavaScript Date, where upstream
// Misskey turns a millisecond value into a Date.
//
// 本家は new Date(ms) で日時を作るので、絶対値が 8.64e15 ミリ秒を超える値は
// Invalid Date になる。Go の time.Time はその外も表せるため、判定を1か所に置く。
package jsdate

// MaxMillis is the largest absolute millisecond value a JavaScript Date holds
// (ECMAScript TimeClip: 8.64e15 ms from the epoch).
const MaxMillis = 8_640_000_000_000_000

// ValidMillis reports whether ms is a time a JavaScript Date can hold. A time
// that is stored needs StorableMillis, which is narrower.
func ValidMillis(ms int64) bool {
	return ms >= -MaxMillis && ms <= MaxMillis
}

// MinStorableMillis and MaxStorableMillis bound the times accepted from a
// request to be stored: 0001-01-02T00:00:00.000Z to 9999-12-30T23:59:59.999Z.
// Such a time has a year from 1 to 9999 in every time zone (UTC-12 to UTC+14).
//
// JavaScript の Date は +275760 年まで持てるが、5 桁の年は Go では扱えない所が多い。
// time.Time の MarshalJSON は error を返し (モデレーションログやエクスポートが
// 欠ける)、ISOLayout で出すと JS の Date が読めない文字列になり、simple protocol の
// 接続では読み戻しの parse にも失敗する。どれも UTC ではなくプロセスや DB セッションの
// 時刻帯で年を見るので、端から 1 日手前を境にする (#3443、#4575)。
const (
	MinStorableMillis int64 = -62_135_510_400_000
	MaxStorableMillis int64 = 253_402_214_399_999
)

// StorableMillis reports whether ms is within MinStorableMillis and
// MaxStorableMillis. Use it instead of ValidMillis for a time that is stored.
func StorableMillis(ms int64) bool {
	return ms >= MinStorableMillis && ms <= MaxStorableMillis
}
