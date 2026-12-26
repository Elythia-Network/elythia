package server

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// identiconMetaStub は enableIdenticonGeneration だけを制御する最小の stub。
type identiconMetaStub struct {
	repository.MetaRepository
	enabled bool
}

func (s identiconMetaStub) Fetch() (*model.Meta, error) {
	return &model.Meta{EnableIdenticonGeneration: s.enabled}, nil
}

func serveIdenticon(t *testing.T, metaRepo repository.MetaRepository) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.GET("/identicon/:x", identiconHandler(metaRepo))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/identicon/u1", nil))
	return rec
}

// identicon は mk-go が実際に PNG バイトを返す route。生成経路と、無効時の
// 透明ピクセル経路の**両方**に CSP を付ける (#2404)。片方だけだと、meta フラグを
// 切り替えただけで header が変わることになる。
//
// upstream の identicon には CSP が無い。他のアセット route と揃えた、upstream より
// 厳しい側の意図的な divergence。
func TestIdenticonHandler_SetsAssetCSP(t *testing.T) {
	cases := []struct {
		name     string
		metaRepo repository.MetaRepository
	}{
		{"生成経路", identiconMetaStub{enabled: true}},
		{"無効時の透明ピクセル経路", identiconMetaStub{enabled: false}},
		{"metaRepo なし (常に生成)", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveIdenticon(t, tc.metaRepo)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
			assert.Equal(t, "default-src 'none'; style-src 'unsafe-inline'",
				rec.Header().Get("Content-Security-Policy"))
			assert.NotEmpty(t, rec.Body.Bytes(), "PNG バイトが返る")
		})
	}
}

// The served PNG has the same pixels as the per-pixel drawing it replaced, for
// every background. Requests run in parallel because they share the encoder's
// buffers.
func TestIdenticonHandler_PixelsUnchanged(t *testing.T) {
	e := echo.New()
	e.GET("/identicon/:x", identiconHandler(nil))
	backgrounds := map[color.RGBA]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 25 {
				seed := fmt.Sprintf("seed-%d-%d", worker, i)
				want := referenceIdenticon(seedRand(seed))
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/identicon/"+seed, nil))
				got, err := png.Decode(bytes.NewReader(rec.Body.Bytes()))
				if !assert.NoError(t, err, seed) || !assert.Equal(t, want.Bounds(), got.Bounds(), seed) {
					return
				}
				for y := range identiconSize {
					for x := range identiconSize {
						if c := color.RGBAModel.Convert(got.At(x, y)); c != want.RGBAAt(x, y) {
							t.Errorf("%s: pixel (%d,%d) = %v, want %v", seed, x, y, c, want.RGBAAt(x, y))
							return
						}
					}
				}
				mu.Lock()
				backgrounds[want.RGBAAt(0, 0)] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	// 左上の色は組ごとに違うとは限らない (同じ色から始まる組がある)。
	starts := map[color.RGBA]bool{}
	for _, pair := range gradientColors {
		starts[pair[0]] = true
	}
	assert.Len(t, backgrounds, len(starts), "some backgrounds were not drawn")
}

func BenchmarkIdenticon(b *testing.B) {
	b.Run("paletted", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var buf bytes.Buffer
			_ = identiconEncoder.Encode(&buf, generateIdenticon(seedRand("u1")))
			b.ReportMetric(float64(buf.Len()), "bytes")
		}
	})
	b.Run("reference", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var buf bytes.Buffer
			_ = png.Encode(&buf, referenceIdenticon(seedRand("u1")))
			b.ReportMetric(float64(buf.Len()), "bytes")
		}
	})
}

// referenceIdenticon is the drawing generateIdenticon replaced: every pixel is
// computed and set on its own.
func referenceIdenticon(rng *rand.Rand) *image.RGBA {
	actualSize := identiconSize - (identiconMargin * 2)
	cellSize := actualSize / identiconN
	sideN := identiconN / 2

	img := image.NewRGBA(image.Rect(0, 0, identiconSize, identiconSize))

	// グラデーション背景
	bgPair := gradientColors[rng.Intn(len(gradientColors))]
	for y := 0; y < identiconSize; y++ {
		for x := 0; x < identiconSize; x++ {
			// 左上→右下の線形グラデーション
			t := float64(x+y) / float64(2*identiconSize)
			r := lerp(bgPair[0].R, bgPair[1].R, t)
			g := lerp(bgPair[0].G, bgPair[1].G, t)
			b := lerp(bgPair[0].B, bgPair[1].B, t)
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}

	// サイドビットマップ生成 (rand(3) == 0 でon)
	side := make([][]bool, sideN)
	for x := range side {
		side[x] = make([]bool, identiconN)
		for y := range side[x] {
			side[x][y] = rng.Intn(3) == 0
		}
	}

	// 中央列
	center := make([]bool, identiconN)
	for i := range center {
		center[i] = rng.Intn(3) == 0
	}

	// 白いブロックを描画
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for x := 0; x < identiconN; x++ {
		for y := 0; y < identiconN; y++ {
			isCenter := x == (identiconN-1)/2
			if isCenter && !center[y] {
				continue
			}
			isLeft := x < (identiconN-1)/2
			if isLeft && !side[x][y] {
				continue
			}
			isRight := x > (identiconN-1)/2
			if isRight && !side[sideN-(x-sideN)][y] {
				continue
			}

			ax := identiconMargin + (cellSize * x)
			ay := identiconMargin + (cellSize * y)
			referenceFillRect(img, ax, ay, cellSize, cellSize, white)
		}
	}

	return img
}

func referenceFillRect(img *image.RGBA, x0, y0, w, h int, c color.RGBA) {
	for y := y0; y < y0+h; y++ {
		for x := x0; x < x0+w; x++ {
			img.Set(x, y, c)
		}
	}
}
