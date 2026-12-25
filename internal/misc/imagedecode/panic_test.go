package imagedecode

import (
	"encoding/binary"
	"image"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The formats registered here exist only in this test binary. Their magic
// never appears in a real image, and image offers no way to unregister them.
const (
	panicOnDecodeMagic = "TESTPANIC-DECODE"
	panicOnConfigMagic = "TESTPANIC-CONFIG"
)

func init() {
	small := func(io.Reader) (image.Config, error) { return image.Config{Width: 1, Height: 1}, nil }
	image.RegisterFormat("test-panic-decode", panicOnDecodeMagic,
		func(io.Reader) (image.Image, error) { panic("decode bug") }, small)
	image.RegisterFormat("test-panic-config", panicOnConfigMagic,
		func(io.Reader) (image.Image, error) { return nil, io.ErrUnexpectedEOF },
		func(io.Reader) (image.Config, error) { panic("config bug") })
}

func TestDecode_PanicBecomesError(t *testing.T) {
	img, err := Decode([]byte(panicOnDecodeMagic + "................"))
	require.ErrorIs(t, err, ErrDecoderPanic)
	assert.Nil(t, img)
}

// A header reader that panics counts as an unreadable header: the budget does
// not refuse the input, and decoding it fails by itself.
func TestDeclaredBudget_HeaderPanicIsUnreadable(t *testing.T) {
	data := []byte(panicOnConfigMagic + "................")
	assert.False(t, ExceedsDecodeBudget(data, MaxPixels))
	_, err := DecodeConfig(data)
	require.ErrorIs(t, err, ErrDecoderPanic)
}

// lutICC returns a minimal RGB profile whose only tag is a lookup table of
// type typ with inputs input channels.
func lutICC(typ string, inputs int) []byte {
	entrySize := 1
	if typ == "mft2" {
		entrySize = 2
	}
	clut := 3 // 出力チャンネル数
	for range inputs {
		clut *= 2 // 格子点数
	}
	tag := make([]byte, 48, 4096)
	copy(tag, typ)
	tag[8], tag[9], tag[10] = byte(inputs), 3, 2
	for i := range 3 { // 単位行列 (s15Fixed16)
		binary.BigEndian.PutUint32(tag[12+i*16:], 0x10000)
	}
	if typ == "mft2" {
		tag = binary.BigEndian.AppendUint16(tag, 256)
		tag = binary.BigEndian.AppendUint16(tag, 256)
	}
	tag = append(tag, make([]byte, (inputs*256+clut+3*256)*entrySize)...)

	p := make([]byte, 144)
	copy(p[12:], "mntrRGB XYZ ")
	copy(p[36:], "acsp")
	p[8] = 2 // v2
	binary.BigEndian.PutUint32(p[128:], 1)
	copy(p[132:], "A2B0")
	binary.BigEndian.PutUint32(p[136:], 144)
	binary.BigEndian.PutUint32(p[140:], uint32(len(tag)))
	p = append(p, tag...)
	binary.BigEndian.PutUint32(p, uint32(len(p)))
	return p
}

func TestDecode_ICCLookupTableChannels(t *testing.T) {
	for _, typ := range []string{"mft1", "mft2"} {
		for inputs, wantErr := range map[int]bool{3: false, 4: false, 5: true, 15: true} {
			err := checkICCProfile(lutICC(typ, inputs))
			if wantErr {
				require.ErrorIs(t, err, ErrMalformedMetadata, "%s with %d channels", typ, inputs)
			} else {
				require.NoError(t, err, "%s with %d channels", typ, inputs)
			}
		}
		_, err := Decode(pngWithChunks(t, pngChunk("iCCP", iccpBody(t, lutICC(typ, 3)))))
		require.NoError(t, err, "a usable lookup table must still decode")
		_, err = Decode(pngWithChunks(t, pngChunk("iCCP", iccpBody(t, lutICC(typ, 5)))))
		require.ErrorIs(t, err, ErrMalformedMetadata)
	}
}
