package imagedecode

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kovidgoyal/imaging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return data
}

// The estimate is what the decoder allocates per component: one 256-byte
// block for every 8x8 pixels of the component.
func TestProgressiveJPEGCoefficientBytes(t *testing.T) {
	cases := map[string]int64{
		// 64x48、3 成分とも間引きなし: 8x6 block x 3 成分。
		"progressive-444.jpg": 8 * 6 * 3 * 256,
		// 64x48、輝度 2x2: MCU は 4x3。輝度は MCU あたり 4 block、色差は 1 block ずつ。
		"progressive-420.jpg": 4*3*4*256 + 2*4*3*256,
		// 64x48、1 成分。
		"progressive-gray.jpg": 8 * 6 * 256,
		// 逐次の JPEG は係数を持たない。
		"baseline-444.jpg": 0,
		// JPEG 以外。
		"plain-rgb8.png": 0,
	}
	for name, want := range cases {
		assert.Equal(t, want, progressiveJPEGCoefficientBytes(readFixture(t, name)), name)
	}
	for _, data := range [][]byte{nil, {0xFF}, {0xFF, 0xD8}, {0xFF, 0xD8, 0xFF}, {0xFF, 0xD8, 0xFF, 0xC2, 0x00}} {
		assert.Zero(t, progressiveJPEGCoefficientBytes(data), "%x", data)
	}
}

// sofOffset returns the offset of the 0xFF of the SOF2 marker.
func sofOffset(t *testing.T, data []byte) int {
	t.Helper()
	i := bytes.Index(data, []byte{0xFF, 0xC2, 0x00, 0x11})
	require.Positive(t, i)
	return i
}

// The markers are read the way the JPEG decoder reads them: bytes it skips
// ahead of the SOF do not hide a progressive frame from the estimate.
//
// いまの imaging は、デコーダの前にメタデータを厳しく読み、余計なバイトのある
// 形の多くを先に断る (RST は通す)。見積もりはその前段に頼らない。
func TestProgressiveJPEGCoefficientBytes_ReadsMarkersLikeTheDecoder(t *testing.T) {
	orig := readFixture(t, "progressive-444.jpg")
	want := progressiveJPEGCoefficientBytes(orig)
	require.Positive(t, want)
	at := sofOffset(t, orig)
	insert := func(extra ...byte) []byte {
		out := append([]byte{}, orig[:at]...)
		out = append(out, extra...)
		return append(out, orig[at:]...)
	}
	cases := map[string][]byte{
		"stray byte":         insert(0x00),
		"stray bytes":        insert(0x12, 0x34, 0x56),
		"fill bytes":         insert(0xFF, 0xFF, 0xFF),
		"stuffed zero":       insert(0xFF, 0x00),
		"restart marker":     insert(0xFF, 0xD0),
		"stray then restart": insert(0x41, 0xFF, 0xD7, 0x42),
	}
	// RST を挟んだ形は、実際に最後までデコードされる。
	img, err := DecodeWithPixelCap(cases["restart marker"], MaxPixels)
	require.NoError(t, err)
	assert.Equal(t, 64, img.Bounds().Dx())
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, want, progressiveJPEGCoefficientBytes(data))
			// 予算を超えるなら、デコーダへ渡す前に断る。
			_, err := DecodeWithPixelCap(data, 64*48)
			require.ErrorIs(t, err, ErrTooManyPixels)
		})
	}
}

// A segment the decoder refuses, or a frame that is not the first one, gives
// no estimate.
func TestProgressiveJPEGCoefficientBytes_FramesTheDecoderDoesNotUse(t *testing.T) {
	orig := readFixture(t, "progressive-444.jpg")
	at := sofOffset(t, orig)

	badFactor := append([]byte{}, orig...)
	badFactor[at+11] = 0x51 // 最初の成分の比を 5x1 に (デコーダは断る)
	assert.Zero(t, progressiveJPEGCoefficientBytes(badFactor))

	badLength := append([]byte{}, orig...)
	badLength[at+3] = 0x10 // 成分の数と合わない長さ
	assert.Zero(t, progressiveJPEGCoefficientBytes(badLength))

	// 逐次の SOF が先にあれば、後ろの SOF2 は使われない。
	baseline := readFixture(t, "baseline-444.jpg")
	bat := bytes.Index(baseline, []byte{0xFF, 0xC0, 0x00, 0x11})
	require.Positive(t, bat)
	both := append([]byte{}, baseline[:bat+2+0x11]...)
	both = append(both, orig[at:]...)
	assert.Zero(t, progressiveJPEGCoefficientBytes(both))

	// 成分が 1 つなら、書かれた比に関わらず 1x1 として数える。
	gray := readFixture(t, "progressive-gray.jpg")
	gat := bytes.Index(gray, []byte{0xFF, 0xC2, 0x00, 0x0B})
	require.Positive(t, gat)
	require.EqualValues(t, 0x11, gray[gat+11])
	gray[gat+11] = 0x22
	// 幅を 65 にする。比を 2x2 のまま数えると、切り上げで block が 1 列多くなる。
	gray[gat+8] = 65
	assert.EqualValues(t, 9*6*256, progressiveJPEGCoefficientBytes(gray))

	truncated := orig[:at+6]
	assert.Zero(t, progressiveJPEGCoefficientBytes(truncated))
}

// The coefficients count against the same budget as the raster: a
// progressive JPEG within the pixel cap is refused once raster plus
// coefficients go over it, and decodes at exactly the budget.
func TestDecode_ProgressiveJPEGCoefficientsCountAgainstTheBudget(t *testing.T) {
	data := readFixture(t, "progressive-444.jpg")
	const px = 64 * 48
	coeff := progressiveJPEGCoefficientBytes(data)
	// ラスタは 1 画素 4 バイトと見積もる (YCbCr)。
	fits := (px*rasterBytesPerPixelBaseline + coeff) / rasterBytesPerPixelBaseline
	require.Greater(t, fits, int64(px), "the pixel cap alone must not be what refuses it")

	_, err := DecodeWithPixelCap(data, fits)
	require.NoError(t, err)
	_, err = DecodeWithPixelCap(data, fits-1)
	require.ErrorIs(t, err, ErrTooManyPixels)

	// drive の経路は係数を数えないので、画素数の上限まで通る。
	_, err = DecodeUpload(data, px)
	require.NoError(t, err)
	_, err = DecodeUpload(data, px-1)
	require.ErrorIs(t, err, ErrTooManyPixels)

	// 逐次の JPEG は、同じ寸法でも画素数の上限まで通る。
	_, err = DecodeWithPixelCap(readFixture(t, "baseline-444.jpg"), px)
	require.NoError(t, err)
}

// The decoder does allocate about what the estimate says: decoding the
// progressive encoding of an image takes that much more than decoding its
// baseline encoding.
func TestProgressiveJPEGCoefficientBytes_MatchesWhatTheDecoderAllocates(t *testing.T) {
	progressive := readFixture(t, "progressive-444-512.jpg")
	baseline := readFixture(t, "baseline-444-512.jpg")
	coeff := progressiveJPEGCoefficientBytes(progressive)
	require.EqualValues(t, 64*64*3*256, coeff)

	// 初回だけの確保が差に乗らないよう、先に 1 回ずつ通す。
	for _, data := range [][]byte{progressive, baseline} {
		_, err := DecodeWithPixelCap(data, MaxPixels)
		require.NoError(t, err)
	}
	allocated := func(data []byte) int64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := DecodeWithPixelCap(data, MaxPixels)
		require.NoError(t, err)
		runtime.ReadMemStats(&after)
		return int64(after.TotalAlloc - before.TotalAlloc)
	}
	extra := allocated(progressive) - allocated(baseline)
	assert.Greater(t, extra, coeff*9/10, "the progressive decode allocates the coefficients")
	assert.Less(t, extra, coeff*2, "the estimate is not off by a multiple")
}

// withSamplingFactors returns the JPEG with the sampling factors of its three
// components replaced. The scan data no longer matches, which is enough for
// what the decoder allocates before it reads the scan.
func withSamplingFactors(t *testing.T, data []byte, y, cb, cr byte) []byte {
	t.Helper()
	at := bytes.Index(data, []byte{0xFF, 0xC0, 0x00, 0x11})
	if at < 0 {
		at = bytes.Index(data, []byte{0xFF, 0xC2, 0x00, 0x11})
	}
	require.Positive(t, at)
	out := append([]byte{}, data...)
	out[at+11], out[at+14], out[at+17] = y, cb, cr
	return out
}

// A JPEG whose first component is not the most densely sampled is refused
// before it is decoded, baseline or progressive, on every entry point: the
// decoder would allocate a raster larger than the declared size.
func TestDecode_JPEGWithInflatedRasterIsRefused(t *testing.T) {
	for _, name := range []string{"baseline-444.jpg", "progressive-444.jpg"} {
		orig := readFixture(t, name)
		for _, hv := range [][3]byte{{0x11, 0x22, 0x22}, {0x11, 0x44, 0x44}, {0x11, 0x21, 0x11}, {0x11, 0x11, 0x12}, {0x21, 0x12, 0x11}} {
			data := withSamplingFactors(t, orig, hv[0], hv[1], hv[2])
			assert.True(t, inspectJPEGFrame(data).rasterInflated, "%s %x", name, hv)
			_, err := DecodeWithPixelCap(data, MaxPixels)
			require.ErrorIs(t, err, ErrTooManyPixels, "%s %x", name, hv)
			_, err = DecodeUpload(data, UpstreamMaxPixels)
			require.ErrorIs(t, err, ErrTooManyPixels, "%s %x", name, hv)
		}
		// 最初の成分が最大なら、普通の形。
		for _, hv := range [][3]byte{{0x11, 0x11, 0x11}, {0x22, 0x11, 0x11}, {0x21, 0x11, 0x11}, {0x22, 0x21, 0x12}, {0x41, 0x11, 0x11}} {
			data := withSamplingFactors(t, orig, hv[0], hv[1], hv[2])
			assert.False(t, inspectJPEGFrame(data).rasterInflated, "%s %x", name, hv)
		}
	}
	// 成分が 1 つなら、比は使われない。
	gray := readFixture(t, "progressive-gray.jpg")
	gat := bytes.Index(gray, []byte{0xFF, 0xC2, 0x00, 0x0B})
	require.Positive(t, gat)
	gray[gat+11] = 0x44
	assert.False(t, inspectJPEGFrame(gray).rasterInflated)
	for _, name := range []string{"baseline-444.jpg", "progressive-420.jpg", "plain-rgb8.png"} {
		assert.False(t, inspectJPEGFrame(readFixture(t, name)).rasterInflated, name)
	}
}

// The premise of the refusal: for such a JPEG the decoder does allocate a
// raster several times the declared size.
func TestJPEGDecoder_InflatesTheRasterOfOddSamplingFactors(t *testing.T) {
	orig := readFixture(t, "baseline-444-512.jpg")
	allocated := func(data []byte) int64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		// 走査のデータは比と合わないので、エラーになってよい。見るのは確保量。
		_, _ = imaging.Decode(bytes.NewReader(data))
		runtime.ReadMemStats(&after)
		return int64(after.TotalAlloc - before.TotalAlloc)
	}
	allocated(orig)
	const px = 512 * 512
	plain := allocated(orig)
	// 横 2 倍・縦 2 倍の 3 面で、1 画素 12 バイト (普通の 4:4:4 は 3 バイト)。
	// 3 成分を 1 つの走査に入れる形では、比の合計の制限でここまで。成分ごとに
	// 走査を分けた JPEG なら、横 4 倍・縦 4 倍の 48 バイトまで届く。
	inflated := allocated(withSamplingFactors(t, orig, 0x11, 0x22, 0x22))
	assert.Greater(t, inflated-plain, int64(px*8))
}
