package mediaproxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingBody counts how much of a response body was read.
type countingBody struct {
	io.Reader
	read *int
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	*b.read += n
	return n, err
}

func (countingBody) Close() error { return nil }

// countingRemote serves one body with the given content type and counts the
// bytes read from it.
type countingRemote struct {
	contentType string
	body        string
	read        int
}

func (r *countingRemote) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {r.contentType}}, ContentLength: -1,
		Body: countingBody{strings.NewReader(r.body), &r.read}, Request: req,
	}, nil
}

// A remote video needs its bytes only when a thumbnail generator is wired, or
// when the video itself is served.
func TestFetchRemote_VideoBodyIsReadOnlyWhenNeeded(t *testing.T) {
	// 宣言が無いときに動画と判定できるよう、WebM の先頭を付ける。
	body := "\x1a\x45\xdf\xa3" + strings.Repeat("x", 4096)
	gen := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(makePNG())
	}))
	defer gen.Close()

	for _, tc := range []struct {
		name, contentType string
		mode              ProxyMode
		generator, reads  bool
	}{
		{"static without a generator", "video/mp4", ModeStatic, false, false},
		{"preview with parameters in the content type", "Video/MP4; codecs=avc1", ModePreview, false, false},
		{"with a generator", "video/mp4", ModeStatic, true, true},
		{"the original", "video/mp4", ModeDefault, false, true},
		{"an undeclared type is sniffed", "application/octet-stream", ModeStatic, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testService(nil)
			if tc.generator {
				s.SetVideoThumbnailGeneratorWithMode(gen.URL, "post")
			}
			remote := &countingRemote{contentType: tc.contentType, body: body}
			s.httpClient = &http.Client{Transport: remote}

			res, err := s.fetchRemote(context.Background(), "https://remote.example/v.mp4", tc.mode, FormatWebP, true)
			require.NoError(t, err)
			defer res.Body.Close()
			if tc.reads {
				assert.Equal(t, len(body), remote.read)
				return
			}
			assert.Zero(t, remote.read, "使わない動画の本文を読んだ")
			assert.Equal(t, "image/png", res.ContentType)
			assert.Empty(t, res.CacheControl, "ダミーのキャッシュの長さが変わった")
		})
	}
}
