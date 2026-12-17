// Package webpenc encodes images as lossy WebP for drive files (webpublic and
// thumbnails) and the media proxy.
//
// The encoder is the system libwebp when the binary is built with the
// webpnative tag and the library can be loaded, and the libwebp compiled to
// WASM (gen2brain/webp on wazero) otherwise.
//
// ネイティブを使うのはエンコードだけ (#4468)。エンコードに渡すのは Elythia が
// デコード・縮小した画素なので、外から来たバイト列をネイティブのコードが読む
// ことは無い。外から来た画像のデコードは、これまでどおり WASM と pure Go で
// 隔離したまま行う (gen2brain/webp は nodynamic でビルドする)。
package webpenc

import (
	"bytes"
	"image"
	"image/draw"

	"github.com/gen2brain/webp"
)

// Encode encodes img as a lossy WebP at the given quality (1-100).
//
// method は 0 (最も速い) に固定する。gen2brain/webp に Method を渡さずに呼んで
// いたころと同じで、ネイティブとWASMのどちらでも同じ設定になる。
func Encode(img image.Image, quality int) ([]byte, error) {
	// どちらの経路にも同じ NRGBA を渡し、乗算済みの RGBA の扱いを揃える。
	n := toNRGBA(img)
	if lib, err := loadNative(); err == nil {
		return lib.encode(n, quality)
	}
	return encodeWASM(n, quality)
}

// Backend reports the encoder Encode uses: "libwebp <version>" for the
// system library, or "wasm" with the reason the system library is not used.
func Backend() string {
	lib, err := loadNative()
	if err != nil {
		return "wasm (" + err.Error() + ")"
	}
	return "libwebp " + lib.version
}

func encodeWASM(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := webp.Encode(&buf, img, webp.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// toNRGBA returns img as an *image.NRGBA, converting it when needed.
//
// libwebp の WebPPictureImportRGBA は乗算済みでない RGBA を受ける。
// `*image.RGBA` は乗算済みなので、そのまま渡すと半透明の色が暗くなる。
func toNRGBA(img image.Image) *image.NRGBA {
	if n, ok := img.(*image.NRGBA); ok {
		return n
	}
	b := img.Bounds()
	n := image.NewNRGBA(b)
	draw.Draw(n, b, img, b.Min, draw.Src)
	return n
}
