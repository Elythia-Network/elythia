package middleware

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// uploadPart is one part of an upload body: a file when file is true.
type uploadPart struct {
	name, value string
	file        bool
}

func uploadBody(t *testing.T, parts []uploadPart) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		if p.file {
			fw, err := w.CreateFormFile(p.name, "a.bin")
			require.NoError(t, err)
			_, err = fw.Write([]byte(p.value))
			require.NoError(t, err)
			continue
		}
		require.NoError(t, w.WriteField(p.name, p.value))
	}
	require.NoError(t, w.Close())
	return w.FormDataContentType(), &buf
}

func fields(n int, size int) []uploadPart {
	out := make([]uploadPart, n)
	for i := range out {
		out[i] = uploadPart{name: fmt.Sprintf("f%d", i), value: strings.Repeat("x", size)}
	}
	return out
}

// runUpload sends body through RequireMultipartFile and ParseMultipartUpload,
// as the server chains them around the route's authentication, and returns
// the recorder, whether the handler ran, and the file it read.
func runUpload(t *testing.T, ct string, body io.Reader) (*httptest.ResponseRecorder, bool, []byte) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/x", body)
	req.Header.Set(echo.HeaderContentType, ct)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetPath(uploadRoute)
	ran := false
	var got []byte
	err := RequireMultipartFile(uploadRoute)(ParseMultipartUpload()(func(c *echo.Context) error {
		ran = true
		fh, err := c.FormFile("file")
		require.NoError(t, err)
		f, err := fh.Open()
		require.NoError(t, err)
		defer f.Close()
		got, err = io.ReadAll(f)
		require.NoError(t, err)
		return c.NoContent(http.StatusOK)
	}))(c)
	require.NoError(t, err)
	return rec, ran, got
}

// An upload holds at most 16 non-file fields of 16KiB each and one file;
// otherwise it is answered with upstream's bare 413 before the next handler.
func TestRequireMultipartFile_PartLimits(t *testing.T) {
	file := uploadPart{name: "file", value: "hello", file: true}
	for _, tc := range []struct {
		name  string
		parts []uploadPart
		ok    bool
	}{
		{"16 fields of 16KiB", append(fields(multipartMaxFields, multipartMaxFieldSize), file), true},
		{"17 fields", append(fields(multipartMaxFields+1, 1), file), false},
		{"a field over 16KiB", append(fields(1, multipartMaxFieldSize+1), file), false},
		{"fields after the file", append([]uploadPart{file}, fields(multipartMaxFields+1, 1)...), false},
		{"two files", []uploadPart{file, {name: "file2", value: "x", file: true}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ct, body := uploadBody(t, tc.parts)
			rec, ran, got := runUpload(t, ct, body)
			if tc.ok {
				assert.True(t, ran)
				assert.Equal(t, http.StatusOK, rec.Code)
				assert.Equal(t, "hello", string(got))
				return
			}
			assert.False(t, ran)
			assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			assert.Empty(t, rec.Body.String())
			assert.Equal(t, "private, max-age=0, must-revalidate", rec.Header().Get("Cache-Control"))
		})
	}
}

// A file larger than the in-memory budget reaches the handler intact through
// the checked body.
func TestRequireMultipartFile_LargeFileIntact(t *testing.T) {
	data := make([]byte, multipartMaxMemory+(1<<20))
	_, err := rand.Read(data)
	require.NoError(t, err)
	ct, body := uploadBody(t, []uploadPart{{name: "i", value: "tok"}, {name: "file", value: string(data), file: true}, {name: "after", value: "x"}})
	rec, ran, got := runUpload(t, ct, body)
	require.True(t, ran)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.True(t, bytes.Equal(data, got), "the file is read as sent")
}

// countingReader counts the bytes read from r.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// Once the parts break the limits the body is not read further, so a large
// part after them is not taken in.
func TestRequireMultipartFile_StopsReadingAtTheLimit(t *testing.T) {
	parts := append(fields(multipartMaxFields+1, 1), uploadPart{name: "big", value: strings.Repeat("x", 20<<20)}, uploadPart{name: "file", value: "hello", file: true})
	ct, body := uploadBody(t, parts)
	total := body.Len()
	cr := &countingReader{r: body}
	rec, ran, _ := runUpload(t, ct, cr)
	assert.False(t, ran)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Less(t, cr.n, 2<<20, "read %d of %d bytes", cr.n, total)
}

// The next handler can read what is left of the body after the form (an
// epilogue after the closing boundary) without an error.
func TestRequireMultipartFile_BodyReadableAfterTheCheck(t *testing.T) {
	ct, body := uploadBody(t, []uploadPart{{name: "file", value: "hello", file: true}})
	body.WriteString("\r\n" + strings.Repeat("e", 1<<20))
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/x", body)
	req.Header.Set(echo.HeaderContentType, ct)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetPath(uploadRoute)
	var rest []byte
	var readErr error
	err := RequireMultipartFile(uploadRoute)(func(c *echo.Context) error {
		rest, readErr = io.ReadAll(c.Request().Body)
		return c.NoContent(http.StatusOK)
	})(c)
	require.NoError(t, err)
	require.NoError(t, readErr)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotEmpty(t, rest, "the epilogue is left for the next handler")
}
