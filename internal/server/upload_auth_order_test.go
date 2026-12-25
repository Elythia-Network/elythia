package server

import (
	"bytes"
	"encoding/json"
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

// uploadCountingBody counts the bytes the server reads from a request body.
type uploadCountingBody struct {
	r io.Reader
	n int
}

func (b *uploadCountingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += n
	return n, err
}

// An upload whose token is missing or unknown is answered through the real
// router without the file being read: authentication runs before the body
// after the "i" field is taken in.
func TestRouter_UploadAuthenticatesBeforeReadingTheFile(t *testing.T) {
	srv := newServerWithTrustProxy(t, nil)
	cases := []struct {
		name, token, wantCode string
	}{
		{"no token", "", "CREDENTIAL_REQUIRED"},
		{"unknown token", "no-such-token", "AUTHENTICATION_FAILED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			if tc.token != "" {
				require.NoError(t, w.WriteField("i", tc.token))
			}
			fw, err := w.CreateFormFile("file", "a.bin")
			require.NoError(t, err)
			_, err = fw.Write([]byte(strings.Repeat("x", 2<<20)))
			require.NoError(t, err)
			require.NoError(t, w.Close())

			body := &uploadCountingBody{r: &buf}
			req := httptest.NewRequest(http.MethodPost, "/api/drive/files/create", body)
			req.Header.Set(echo.HeaderContentType, w.FormDataContentType())
			rec := httptest.NewRecorder()
			srv.echo.ServeHTTP(rec, req)

			require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
			var out struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
			assert.Equal(t, tc.wantCode, out.Error.Code)
			assert.Less(t, body.n, 256<<10, "read %d bytes of the upload before answering", body.n)
		})
	}
}

// A body sent to an upload route as JSON without a token is cut off at the
// 1MiB of /api by the real middleware chain: nothing ahead of the
// authentication reads more of it.
func TestRouter_UploadRouteReadsNoMoreThanAPILimitOfJSON(t *testing.T) {
	srv := newServerWithTrustProxy(t, nil)
	const size = 8 << 20
	for _, path := range []string{"/api/drive/files/create", "/api/drive/files/create-chunked/append"} {
		for _, chunked := range []bool{false, true} {
			body := &uploadCountingBody{r: strings.NewReader(strings.Repeat("a", size))}
			req := httptest.NewRequest(http.MethodPost, path, body)
			req.ContentLength = size
			if chunked {
				req.ContentLength = -1
			}
			req.Header.Set(echo.HeaderContentType, "application/json")
			rec := httptest.NewRecorder()
			srv.echo.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "%s chunked=%v: %s", path, chunked, rec.Body.String())
			// 上限を超えたかを見るための 1 バイトだけ、上限より多く読む。
			assert.LessOrEqual(t, body.n, (1<<20)+1, "%s chunked=%v", path, chunked)
		}
	}
}

// Once authenticated, the rest of the upload is checked on the route: more
// fields after the file than upstream's limit is upstream's bare 413.
func TestRouter_UploadChecksTheRestAfterAuthentication(t *testing.T) {
	srv := newServerWithTrustProxy(t, nil)
	cleanupPluginAccountUsers(t, serverIntegrationDB, "uploadorder")
	createLocalUser(t, serverIntegrationDB, "uploadorder1", "uploadorder", "uploadordertokAA", "pw", false)

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("i", "uploadordertokAA"))
	fw, err := w.CreateFormFile("file", "a.bin")
	require.NoError(t, err)
	_, err = fw.Write([]byte("x"))
	require.NoError(t, err)
	for i := 0; i < 17; i++ {
		require.NoError(t, w.WriteField("after", "x"))
	}
	require.NoError(t, w.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/drive/files/create", &buf)
	req.Header.Set(echo.HeaderContentType, w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.echo.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Body.String())
}
