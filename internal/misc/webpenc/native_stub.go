//go:build !(webpnative && linux && (amd64 || arm64))

package webpenc

import (
	"errors"
	"image"
)

// errNotBuilt is returned when the binary is built without the webpnative tag.
var errNotBuilt = errors.New("built without the webpnative tag")

type nativeLib struct {
	version string
	// encodeFn stands in for libwebp in tests of this build, which cannot
	// load the library.
	encodeFn func(*image.NRGBA, int) ([]byte, error)
}

// loadNative is a variable so that tests can stand in a library.
var loadNative = func() (*nativeLib, error) { return nil, errNotBuilt }

func (l *nativeLib) encode(img *image.NRGBA, quality int) ([]byte, error) {
	if l.encodeFn == nil {
		return nil, errNotBuilt
	}
	return l.encodeFn(img, quality)
}
