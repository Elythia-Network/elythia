//go:build webpnative && linux && (amd64 || arm64)

package webpenc

import (
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// libName is the soname of libwebp. 開発用の libwebp.so (dev パッケージの
// symlink) ではなく、実行用のパッケージが置く soname を開く。
const libName = "libwebp.so.7"

// encoderABIVersion is WEBP_ENCODER_ABI_VERSION of libwebp 1.0-1.4.
//
// libwebp は上位 8 bit (メジャー) だけを照合する。1.5 の 0x0210 の
// ライブラリも 0x020f を受けるので、古いほうを渡して 1.3 (Ubuntu 24.04) でも動かす。
const encoderABIVersion = 0x020f

// webpConfig mirrors struct WebPConfig of webp/encode.h (116 bytes).
type webpConfig struct {
	Lossless         int32
	Quality          float32
	Method           int32
	ImageHint        int32
	TargetSize       int32
	TargetPSNR       float32
	Segments         int32
	SnsStrength      int32
	FilterStrength   int32
	FilterSharpness  int32
	FilterType       int32
	Autofilter       int32
	AlphaCompression int32
	AlphaFiltering   int32
	AlphaQuality     int32
	Pass             int32
	ShowCompressed   int32
	Preprocessing    int32
	Partitions       int32
	PartitionLimit   int32
	EmulateJPEGSize  int32
	ThreadLevel      int32
	LowMemory        int32
	NearLossless     int32
	Exact            int32
	UseDeltaPalette  int32
	UseSharpYUV      int32
	Qmin             int32
	Qmax             int32
}

// webpPicture mirrors struct WebPPicture of webp/encode.h (256 bytes on
// LP64).
type webpPicture struct {
	UseARGB       int32
	Colorspace    int32
	Width         int32
	Height        int32
	Y, U, V       uintptr
	YStride       int32
	UVStride      int32
	A             uintptr
	AStride       int32
	_             [2]uint32
	ARGB          uintptr
	ARGBStride    int32
	_             [3]uint32
	Writer        uintptr
	CustomPtr     unsafe.Pointer
	ExtraInfoType int32
	ExtraInfo     uintptr
	Stats         uintptr
	ErrorCode     int32
	ProgressHook  uintptr
	UserData      uintptr
	_             [3]uint32
	_, _          uintptr
	_             [8]uint32
	Memory        uintptr
	MemoryARGB    uintptr
	_             [2]uintptr
}

// webpMemoryWriter mirrors struct WebPMemoryWriter of webp/encode.h.
type webpMemoryWriter struct {
	Mem     *byte
	Size    uintptr
	MaxSize uintptr
	_       [1]uint32
}

type nativeLib struct {
	version string

	configInit  func(*webpConfig, int32, float32, int32) int32
	validate    func(*webpConfig) int32
	pictureInit func(*webpPicture, int32) int32
	importRGBA  func(*webpPicture, *byte, int32) int32
	encodeFn    func(*webpConfig, *webpPicture) int32
	pictureFree func(*webpPicture)
	writerInit  func(*webpMemoryWriter)
	writerClear func(*webpMemoryWriter)
	// memoryWrite is the address of WebPMemoryWrite, given to libwebp as the
	// writer. Go の関数を callback にしないので、purego.NewCallback の上限
	// (プロセスで 2000 個) を使わない。
	memoryWrite uintptr
}

var loadNative = sync.OnceValues(openNative)

func openNative() (lib *nativeLib, err error) {
	h, err := purego.Dlopen(libName, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("cannot load %s: %w", libName, err)
	}
	// RegisterLibFunc は symbol が無いと panic する。古すぎる libwebp で起動を
	// 止めず、WASM に戻る。
	defer func() {
		if r := recover(); r != nil {
			lib, err = nil, fmt.Errorf("%s: %v", libName, r)
		}
	}()
	l := &nativeLib{}
	purego.RegisterLibFunc(&l.configInit, h, "WebPConfigInitInternal")
	purego.RegisterLibFunc(&l.validate, h, "WebPValidateConfig")
	purego.RegisterLibFunc(&l.pictureInit, h, "WebPPictureInitInternal")
	purego.RegisterLibFunc(&l.importRGBA, h, "WebPPictureImportRGBA")
	purego.RegisterLibFunc(&l.encodeFn, h, "WebPEncode")
	purego.RegisterLibFunc(&l.pictureFree, h, "WebPPictureFree")
	purego.RegisterLibFunc(&l.writerInit, h, "WebPMemoryWriterInit")
	purego.RegisterLibFunc(&l.writerClear, h, "WebPMemoryWriterClear")
	var getVersion func() int32
	purego.RegisterLibFunc(&getVersion, h, "WebPGetEncoderVersion")
	if l.memoryWrite, err = purego.Dlsym(h, "WebPMemoryWrite"); err != nil {
		return nil, fmt.Errorf("%s: %w", libName, err)
	}
	// ABI の照合は WebPConfigInitInternal / WebPPictureInitInternal が行い、合わなければ
	// 0 を返す (encode がエラーにする)。ここでは表示用の版だけを読む。
	v := getVersion()
	l.version = fmt.Sprintf("%d.%d.%d", v>>16, v>>8&0xff, v&0xff)
	return l, nil
}

var errEncode = errors.New("webpenc: libwebp failed to encode")

// maxDimension is WEBP_MAX_DIMENSION.
const maxDimension = 16383

func (l *nativeLib) encode(img *image.NRGBA, quality int) ([]byte, error) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("%w: empty image", errEncode)
	}
	// WebP の寸法の上限は 16383。先に断っておくと、寸法の int32 への変換が溢れない。
	if w > maxDimension || h > maxDimension {
		return nil, fmt.Errorf("%w: %dx%d exceeds the WebP limit", errEncode, w, h)
	}
	// libwebp は Pix を stride で h 行読む。足りない Pix を渡すと C が範囲外を読む。
	if img.Stride < 4*w || img.Stride > math.MaxInt32 || len(img.Pix) < (h-1)*img.Stride+4*w {
		return nil, fmt.Errorf("%w: pixel buffer is too short", errEncode)
	}
	// C に渡す Go のメモリは、呼び出しの間 GC に動かされないよう固定する。
	// picture は writer (Go のメモリ) を指したまま C に渡るので、どちらも heap に置く。
	config, pic, writer := new(webpConfig), new(webpPicture), new(webpMemoryWriter)
	var pinner runtime.Pinner
	defer pinner.Unpin()
	pinner.Pin(config)
	pinner.Pin(pic)
	pinner.Pin(writer)
	pinner.Pin(&img.Pix[0])

	if l.configInit(config, 0, float32(quality), encoderABIVersion) == 0 {
		return nil, fmt.Errorf("%w: WebPConfigInit", errEncode)
	}
	config.Method = 0
	if l.validate(config) == 0 {
		return nil, fmt.Errorf("%w: invalid config (quality %d)", errEncode, quality)
	}
	if l.pictureInit(pic, encoderABIVersion) == 0 {
		return nil, fmt.Errorf("%w: WebPPictureInit", errEncode)
	}
	defer l.pictureFree(pic)
	pic.UseARGB = 1
	pic.Width, pic.Height = int32(w), int32(h)
	if l.importRGBA(pic, &img.Pix[0], int32(img.Stride)) == 0 {
		return nil, fmt.Errorf("%w: WebPPictureImportRGBA (code %d)", errEncode, pic.ErrorCode)
	}

	l.writerInit(writer)
	defer l.writerClear(writer)
	pic.Writer = l.memoryWrite
	pic.CustomPtr = unsafe.Pointer(writer)
	if l.encodeFn(config, pic) == 0 {
		return nil, fmt.Errorf("%w: WebPEncode (code %d)", errEncode, pic.ErrorCode)
	}
	// writer の中身は WebPMemoryWriterClear で解放されるので、Go の slice に写す。
	return append([]byte(nil), unsafe.Slice(writer.Mem, writer.Size)...), nil
}
