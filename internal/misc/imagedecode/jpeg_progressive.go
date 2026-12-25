package imagedecode

// jpegBlockBytes is the size of one coefficient block of imaging's JPEG
// decoder ([64]int32).
const jpegBlockBytes = 256

// jpegFrame is what the first SOF segment of a JPEG says about the memory
// imaging's decoder takes for it.
type jpegFrame struct {
	// coefficientBytes is what the decoder allocates for the coefficients of a
	// progressive JPEG, on top of the decoded raster. 0 for a baseline JPEG.
	coefficientBytes int64
	// rasterInflated reports that a component samples more densely than the
	// first one.
	//
	// デコーダは MCU の数を**最初の成分の比**で数え、ラスタを**最大の比**で
	// 確保する。最初の成分が最大でないと、ラスタが宣言の寸法より横に
	// maxH/h0 倍、縦に maxV/v0 倍 (最大で 16 倍) 大きくなり、画素数からの
	// 見積もりが成り立たない。普通のエンコーダは最初の成分 (Y) を最大にする。
	rasterInflated bool
}

// progressiveJPEGCoefficientBytes returns inspectJPEGFrame(data).coefficientBytes.
func progressiveJPEGCoefficientBytes(data []byte) int64 {
	return inspectJPEGFrame(data).coefficientBytes
}

// inspectJPEGFrame reads the first SOF segment of data. It returns the zero
// jpegFrame for data that is not a JPEG, or whose frame the decoder refuses
// before allocating for it.
//
// **プログレッシブ JPEG は、スキャンをまたいで係数を持つ。** デコーダは成分ごとに
// 8x8 画素あたり 1 つの block (256 バイト) を確保するので、フル解像度の成分
// 1 つにつき 1 画素 4 バイト、3 成分 4:4:4 なら 12 バイトになる。ラスタとは別に
// 確保され、全部に書き込まれる。画素数とラスタの大きさだけを見ていると、
// この分が予算に入らない。
//
// **マーカーの読み方は、デコーダと同じにする** (0xFF 以外のバイトを読み飛ばす、
// 0xFF の埋め草を飛ばす、最初の SOF を使う)。ここだけ厳しく読むと、SOF の前に
// 余計なバイトを置くだけで、デコーダには見える SOF2 を見落とす。
func inspectJPEGFrame(data []byte) jpegFrame {
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		return jpegFrame{}
	}
	pos := 2
	for {
		if pos+2 > len(data) {
			return jpegFrame{}
		}
		b0, b1 := data[pos], data[pos+1]
		pos += 2
		for b0 != 0xFF {
			if pos >= len(data) {
				return jpegFrame{}
			}
			b0, b1 = b1, data[pos]
			pos++
		}
		marker := b1
		if marker == 0 {
			continue
		}
		for marker == 0xFF {
			if pos >= len(data) {
				return jpegFrame{}
			}
			marker = data[pos]
			pos++
		}
		if marker == 0xD9 {
			return jpegFrame{}
		}
		if marker >= 0xD0 && marker <= 0xD7 {
			continue
		}
		if pos+2 > len(data) {
			return jpegFrame{}
		}
		n := int(data[pos])<<8 + int(data[pos+1]) - 2
		pos += 2
		if n < 0 || pos+n > len(data) {
			return jpegFrame{}
		}
		switch marker {
		case 0xC0, 0xC1:
			// 最初の SOF が逐次なら、係数は持たない (2 つ目の SOF はデコーダが断る)。
			return readJPEGSOF(data[pos:pos+n], false)
		case 0xC2:
			return readJPEGSOF(data[pos:pos+n], true)
		case 0xDA:
			// SOF より前の SOS は、デコーダが断る。
			return jpegFrame{}
		}
		pos += n
	}
}

// readJPEGSOF reads the body of a SOF0 / SOF1 / SOF2 segment. A segment the
// decoder refuses gives the zero jpegFrame: nothing is allocated for it.
func readJPEGSOF(sof []byte, progressive bool) jpegFrame {
	var nComp int
	switch len(sof) {
	case 6 + 3*1:
		nComp = 1
	case 6 + 3*3:
		nComp = 3
	case 6 + 3*4:
		nComp = 4
	default:
		return jpegFrame{}
	}
	height := int64(sof[1])<<8 | int64(sof[2])
	width := int64(sof[3])<<8 | int64(sof[4])
	var frame jpegFrame
	var h0, v0, mxx, myy int64
	for i := range nComp {
		hv := sof[7+3*i]
		h, v := int64(hv>>4), int64(hv&0x0F)
		if h < 1 || h > 4 || v < 1 || v > 4 {
			return jpegFrame{}
		}
		if nComp == 1 {
			// 成分が 1 つのとき、デコーダは標本化の比を 1x1 として扱う。
			h, v = 1, 1
		}
		if i == 0 {
			// MCU の数は、最初の成分の比で決まる。
			h0, v0 = h, v
			mxx = (width + 8*h - 1) / (8 * h)
			myy = (height + 8*v - 1) / (8 * v)
		}
		if h > h0 || v > v0 {
			frame.rasterInflated = true
		}
		if progressive {
			frame.coefficientBytes += mxx * myy * h * v * jpegBlockBytes
		}
	}
	return frame
}
