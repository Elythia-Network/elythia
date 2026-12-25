package imagedecode

import (
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const magickProbeEnv = "IMAGEDECODE_TEST_MAGICK_PROBE"

// Data the Go decoders cannot read must not reach a `magick` on the host.
//
// imaging は `magick` を探した結果をプロセスで 1 度しか求めないので、偽の
// `magick` を PATH に置いた別プロセスで流す。
func TestDecode_NeverRunsMagick(t *testing.T) {
	inputs := map[string]func(t *testing.T) []byte{
		"unknown format": func(*testing.T) []byte { return []byte("not an image the decoders know") },
		// ヘッダは読めて、本体が途中で切れた画像。
		"broken PNG": func(t *testing.T) []byte {
			b := encodePNG(t, solid(64, 64, color.NRGBA{R: 255, A: 255}))
			return b[:len(b)-30]
		},
		"broken APNG": func(t *testing.T) []byte {
			b := insertPNGChunk(t, encodePNG(t, solid(64, 64, color.NRGBA{R: 255, A: 255})), "acTL", make([]byte, 8))
			i := len(b) - 30 // IDAT の中
			b[i], b[i+1] = ^b[i], ^b[i+1]
			return b
		},
		"broken WebP": func(t *testing.T) []byte {
			frame := encodeFrameChunks(t, solid(64, 64, color.NRGBA{R: 255, A: 255}), true)
			for i := 13; i < len(frame); i++ {
				frame[i] = 0xFF
			}
			return riffWebP(frame)
		},
	}
	if name := os.Getenv(magickProbeEnv); name != "" {
		_, err := Decode(inputs[name](t))
		require.Error(t, err)
		return
	}

	for name := range inputs {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "called")
			script := "#!/bin/sh\n: > '" + marker + "'\nexit 1\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "magick"), []byte(script), 0o700))

			cmd := exec.Command(os.Args[0], "-test.run=^TestDecode_NeverRunsMagick$")
			cmd.Env = append(os.Environ(), magickProbeEnv+"="+name, "PATH="+dir)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.NoFileExists(t, marker, "magick must not be started")
		})
	}
}
