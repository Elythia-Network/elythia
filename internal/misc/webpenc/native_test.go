//go:build webpnative && linux && (amd64 || arm64)

package webpenc

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/color"
	"os"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	xwebp "golang.org/x/image/webp"
)

// requireNativeFlag makes a missing libwebp fail instead of skip, like
// MK_WEBPENC_REQUIRE_NATIVE. image のビルドで distroless の中から流すときに使う
// (exec 形式の RUN は環境変数を 1 回だけ渡せず、ENV は image に残る)。
var requireNativeFlag = flag.Bool("webpenc.require-native", false, "fail when libwebp cannot be loaded")

// nativeChecked records that a test loaded libwebp.
var nativeChecked bool

// TestMain fails a run with -webpenc.require-native in which no test loaded
// libwebp. image のビルドは -test.run でテストを絞って流すので、名前を変えて
// 何も当たらなくなると、確かめずに通ってしまう (Go は 0 件を成功にする)。
func TestMain(m *testing.M) {
	flag.Parse()
	code := m.Run()
	if code == 0 && *requireNativeFlag && !nativeChecked {
		fmt.Fprintln(os.Stderr, "webpenc: -webpenc.require-native was given but no test loaded libwebp")
		code = 1
	}
	os.Exit(code)
}

// requireNative skips the test when libwebp cannot be loaded, unless
// MK_WEBPENC_REQUIRE_NATIVE is set (CI sets it, so a missing library fails
// instead of passing as skipped).
func requireNative(t *testing.T) *nativeLib {
	t.Helper()
	lib, err := loadNative()
	if err != nil {
		if *requireNativeFlag || os.Getenv("MK_WEBPENC_REQUIRE_NATIVE") != "" {
			t.Fatalf("libwebp is required: %v", err)
		}
		t.Skipf("libwebp is not available: %v", err)
	}
	nativeChecked = true
	return lib
}

// TestNativeLayout checks the Go structs against the C layout of
// webp/encode.h (libwebp 1.5.0, x86_64, measured with gcc's sizeof/offsetof).
// arm64 も LP64 で同じ配置になる (公開する image は amd64 だけで、arm64 では測っていない)。
func TestNativeLayout(t *testing.T) {
	var c webpConfig
	assert.Equal(t, uintptr(116), unsafe.Sizeof(c))
	assert.Equal(t, uintptr(8), unsafe.Offsetof(c.Method))
	assert.Equal(t, uintptr(112), unsafe.Offsetof(c.Qmax))

	var p webpPicture
	assert.Equal(t, uintptr(256), unsafe.Sizeof(p))
	assert.Equal(t, uintptr(80), unsafe.Offsetof(p.ARGBStride))
	assert.Equal(t, uintptr(96), unsafe.Offsetof(p.Writer))
	assert.Equal(t, uintptr(104), unsafe.Offsetof(p.CustomPtr))
	assert.Equal(t, uintptr(136), unsafe.Offsetof(p.ErrorCode))
	assert.Equal(t, uintptr(232), unsafe.Offsetof(p.MemoryARGB))

	var w webpMemoryWriter
	assert.Equal(t, uintptr(32), unsafe.Sizeof(w))
	assert.Equal(t, uintptr(8), unsafe.Offsetof(w.Size))
}

func TestNativeEncode(t *testing.T) {
	lib := requireNative(t)
	assert.True(t, strings.HasPrefix(Backend(), "libwebp 1."), Backend())

	checkEncode(t, func(img image.Image, q int) ([]byte, error) { return lib.encode(toNRGBA(img), q) },
		gradient(96, 64, 5, 9))

	// quality は効く (method を固定しても、低い quality のほうが小さい)。
	src := gradient(256, 256, 0, 0)
	low, err := lib.encode(src, 10)
	require.NoError(t, err)
	high, err := lib.encode(src, 95)
	require.NoError(t, err)
	assert.Less(t, len(low), len(high))

	// 行に余りのある SubImage (Stride > 4*幅) も、stride どおりに読む。
	wide := gradient(160, 64, 0, 0)
	sub := wide.SubImage(image.Rect(20, 0, 116, 64)).(*image.NRGBA)
	require.Greater(t, sub.Stride, 4*sub.Rect.Dx())
	checkEncode(t, func(img image.Image, q int) ([]byte, error) { return lib.encode(toNRGBA(img), q) }, sub)

	_, err = lib.encode(image.NewNRGBA(image.Rect(0, 0, 0, 0)), 77)
	assert.ErrorIs(t, err, errEncode)
	short := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	short.Pix = short.Pix[:len(short.Pix)-1]
	_, err = lib.encode(short, 77)
	assert.ErrorIs(t, err, errEncode, "a pixel buffer shorter than the image is rejected before libwebp reads it")
	_, err = lib.encode(&image.NRGBA{Rect: image.Rect(0, 0, maxDimension+1, 1), Stride: 4 * (maxDimension + 1), Pix: make([]byte, 4*(maxDimension+1))}, 77)
	require.ErrorIs(t, err, errEncode, "wider than WEBP_MAX_DIMENSION")
	assert.Contains(t, err.Error(), "exceeds the WebP limit", "rejected before the dimensions are converted to int32")
	_, err = lib.encode(src, 101)
	assert.ErrorIs(t, err, errEncode, "quality out of range is rejected by WebPValidateConfig")
}

// TestEncodePrefersNative checks that Encode goes through the loaded library.
// libwebp の版によっては WASM と同じバイト列を出すので、出力では区別できない。
// WebPEncode を必ず失敗させて、エラーが返ることで通った経路を見る。
func TestEncodePrefersNative(t *testing.T) {
	lib := requireNative(t)
	orig := loadNative
	t.Cleanup(func() { loadNative = orig })
	failing := *lib
	failing.encodeFn = func(*webpConfig, *webpPicture) int32 { return 0 }
	loadNative = func() (*nativeLib, error) { return &failing, nil }

	_, err := Encode(gradient(16, 16, 0, 0), 77)
	assert.ErrorIs(t, err, errEncode)
}

// TestNativeEncodeAlpha checks that a semi-transparent image keeps its alpha,
// including a webpublic-sized one. アルファ付きは可逆の圧縮器も通るので、musl
// (fakecgo のスレッドのスタックが小さい) でも大きな画像で確かめる。
func TestNativeEncodeAlpha(t *testing.T) {
	lib := requireNative(t)
	for _, size := range []int{64, 2048} {
		src := image.NewNRGBA(image.Rect(0, 0, size, size))
		for y := range size {
			for x := range size {
				src.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 90, A: uint8(64 + (x+y)%128)})
			}
		}
		data, err := lib.encode(src, 77)
		require.NoError(t, err, size)
		got, err := xwebp.Decode(bytes.NewReader(data))
		require.NoError(t, err, size)
		require.Equal(t, src.Bounds(), got.Bounds(), size)
		var diff, n float64
		for y := 0; y < size; y += 7 {
			for x := 0; x < size; x += 7 {
				_, _, _, a := got.At(x, y).RGBA()
				d := float64(a>>8) - float64(src.NRGBAAt(x, y).A)
				if d < 0 {
					d = -d
				}
				diff += d
				n++
			}
		}
		assert.Less(t, diff/n, 4.0, "alpha of %dx%d", size, size)
	}
}
