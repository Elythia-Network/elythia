//go:build !(webpnative && linux && (amd64 || arm64))

package webpenc

import (
	"image"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeNotBuilt(t *testing.T) {
	_, err := loadNative()
	require.ErrorIs(t, err, errNotBuilt)
	assert.Equal(t, "wasm (built without the webpnative tag)", Backend())
	_, err = (&nativeLib{}).encode(image.NewNRGBA(image.Rect(0, 0, 1, 1)), 77)
	assert.ErrorIs(t, err, errNotBuilt)
}

// TestEncodePrefersNative checks that Encode hands the image, as NRGBA, to
// the library when it loads.
func TestEncodePrefersNative(t *testing.T) {
	orig := loadNative
	t.Cleanup(func() { loadNative = orig })
	var gotQuality int
	var gotImg *image.NRGBA
	loadNative = func() (*nativeLib, error) {
		return &nativeLib{version: "9.9.9", encodeFn: func(img *image.NRGBA, q int) ([]byte, error) {
			gotImg, gotQuality = img, q
			return []byte("native"), nil
		}}, nil
	}

	rgba := image.NewRGBA(image.Rect(0, 0, 2, 2))
	out, err := Encode(rgba, 77)
	require.NoError(t, err)
	assert.Equal(t, []byte("native"), out)
	assert.Equal(t, 77, gotQuality)
	require.NotNil(t, gotImg)
	assert.Equal(t, rgba.Bounds(), gotImg.Bounds())
	assert.Equal(t, "libwebp 9.9.9", Backend())
}
