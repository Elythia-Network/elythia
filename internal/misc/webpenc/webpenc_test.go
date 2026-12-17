package webpenc

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	xwebp "golang.org/x/image/webp"
)

// gradient returns a smooth w x h image, offset by (ox, oy), that lossy
// WebP keeps close to the source.
func gradient(w, h, ox, oy int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(ox, oy, ox+w, oy+h))
	for y := oy; y < oy+h; y++ {
		for x := ox; x < ox+w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x - ox) * 255 / w), G: uint8((y - oy) * 255 / h), B: 160, A: 255,
			})
		}
	}
	return img
}

// meanAbsDiff returns the mean absolute difference per channel (RGB) between
// src and the decoded image, which has its origin at (0, 0).
func meanAbsDiff(t *testing.T, src image.Image, got image.Image) float64 {
	t.Helper()
	b := src.Bounds()
	require.Equal(t, b.Dx(), got.Bounds().Dx())
	require.Equal(t, b.Dy(), got.Bounds().Dy())
	var sum, n float64
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r1, g1, b1, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			r2, g2, b2, _ := got.At(x, y).RGBA()
			for _, d := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}} {
				diff := float64(d[0]>>8) - float64(d[1]>>8)
				if diff < 0 {
					diff = -diff
				}
				sum += diff
				n++
			}
		}
	}
	return sum / n
}

// checkEncode encodes src with enc and checks the result is a WebP close to
// src.
func checkEncode(t *testing.T, enc func(image.Image, int) ([]byte, error), src image.Image) {
	t.Helper()
	data, err := enc(src, 77)
	require.NoError(t, err)
	got, err := xwebp.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	// 非可逆なので一致はしない。チャネルの取り違えや stride の誤りなら数十になる。
	assert.Less(t, meanAbsDiff(t, src, got), 12.0)
}

func TestEncodeWASM(t *testing.T) {
	checkEncode(t, encodeWASM, gradient(96, 64, 0, 0))
}

func TestEncode(t *testing.T) {
	// どちらの経路でも、原点の無い画像 (SubImage) と NRGBA 以外の型を読める。
	t.Run("offset origin", func(t *testing.T) { checkEncode(t, Encode, gradient(96, 64, 7, 3)) })
	t.Run("rgba", func(t *testing.T) {
		src := gradient(96, 64, 0, 0)
		rgba := image.NewRGBA(src.Bounds())
		for y := 0; y < 64; y++ {
			for x := 0; x < 96; x++ {
				rgba.Set(x, y, src.At(x, y))
			}
		}
		checkEncode(t, Encode, rgba)
	})
}

func TestToNRGBA(t *testing.T) {
	n := gradient(4, 4, 0, 0)
	assert.Same(t, n, toNRGBA(n))

	// 半透明の RGBA (乗算済み) は、乗算していない値に直す。
	rgba := image.NewRGBA(image.Rect(0, 0, 1, 1))
	rgba.SetRGBA(0, 0, color.RGBA{R: 100, A: 128})
	got := toNRGBA(rgba)
	assert.Equal(t, color.NRGBA{R: 199, A: 128}, got.NRGBAAt(0, 0))
}

func TestEncodeWASMError(t *testing.T) {
	_, err := encodeWASM(image.NewNRGBA(image.Rect(0, 0, 0, 0)), 77)
	assert.Error(t, err)
}

// TestEncodeSemiTransparentRGBA checks that a premultiplied *image.RGBA is
// encoded with its straight colours on either encoder.
// 乗算済みのまま渡すと、半透明の色が暗くなる。
func TestEncodeSemiTransparentRGBA(t *testing.T) {
	want := color.NRGBA{R: 200, G: 120, B: 40, A: 128}
	rgba := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			rgba.Set(x, y, want)
		}
	}
	data, err := Encode(rgba, 90)
	require.NoError(t, err)
	got, err := xwebp.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	c := color.NRGBAModel.Convert(got.At(16, 16)).(color.NRGBA)
	assert.InDelta(t, want.A, c.A, 6)
	assert.InDelta(t, want.R, c.R, 12)
	assert.InDelta(t, want.G, c.G, 12)
	assert.InDelta(t, want.B, c.B, 12)
}
