package middleware

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// RequireMultipartFile reads an upload only up to its file part, so the file
// is not taken in before the request is authenticated.
func TestRequireMultipartFile_DoesNotReadTheFile(t *testing.T) {
	big := strings.Repeat("x", 8<<20)
	ct, body := uploadBody(t, []uploadPart{{name: "i", value: "tok"}, {name: "file", value: big, file: true}})
	cr := &countingReader{r: body}
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/x", cr)
	req.Header.Set(echo.HeaderContentType, ct)
	c := e.NewContext(req, httptest.NewRecorder())
	c.SetPath(uploadRoute)
	readAtNext := -1
	err := RequireMultipartFile(uploadRoute)(func(c *echo.Context) error {
		readAtNext = cr.n
		token, ok := multipartPrefixToken(c)
		assert.True(t, ok)
		assert.Equal(t, "tok", token)
		return nil
	})(c)
	require.NoError(t, err)
	require.GreaterOrEqual(t, readAtNext, 0, "the next handler must run")
	assert.Less(t, readAtNext, 64<<10, "read %d bytes before the next handler", readAtNext)
}

// authThroughUpload runs RequireMultipartFile and the auth middleware in the
// server's order and returns the authenticated user ID ("" when anonymous).
func authThroughUpload(t *testing.T, path string, guard bool, ct string, body io.Reader, header map[string]string) string {
	t.Helper()
	userRepo := testutil.NewMockUserRepository()
	userRepo.Tokens["uploadtokenAAAAA"] = &model.User{ID: "userU", Username: "u"}
	auth := NewAuthMiddleware(userRepo, testutil.NewMockAccessTokenRepository())
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set(echo.HeaderContentType, ct)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	c := e.NewContext(req, httptest.NewRecorder())
	c.SetPath(path)
	gotID := ""
	h := auth.Authenticate()(func(c *echo.Context) error {
		if u := GetUser(c); u != nil {
			gotID = u.ID
		}
		// 認証の後でも本文が元のまま読めること。
		fh, err := c.FormFile("file")
		require.NoError(t, err)
		f, err := fh.Open()
		require.NoError(t, err)
		defer f.Close()
		b, err := io.ReadAll(f)
		require.NoError(t, err)
		assert.Equal(t, "hello", string(b))
		return nil
	})
	if guard {
		h = RequireMultipartFile(uploadRoute)(h)
	}
	require.NoError(t, h(c))
	return gotID
}

// Only an "i" field sent before the file part authenticates a multipart
// request, as upstream reads the parts in order (#3330 keeps ?i= ignored).
func TestAuthenticate_MultipartTokenBeforeTheFileOnly(t *testing.T) {
	file := uploadPart{name: "file", value: "hello", file: true}
	tok := uploadPart{name: "i", value: "uploadtokenAAAAA"}
	for _, route := range []struct {
		name  string
		path  string
		guard bool
	}{
		{"upload route", uploadRoute, true},
		{"other multipart route", "/api/drive/files/create-chunked/append", false},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Run("token before the file", func(t *testing.T) {
				ct, body := uploadBody(t, []uploadPart{{name: "name", value: "a"}, tok, file})
				assert.Equal(t, "userU", authThroughUpload(t, route.path, route.guard, ct, body, nil))
			})
			t.Run("token after the file", func(t *testing.T) {
				ct, body := uploadBody(t, []uploadPart{file, tok})
				assert.Empty(t, authThroughUpload(t, route.path, route.guard, ct, body, nil))
			})
			t.Run("bearer token", func(t *testing.T) {
				ct, body := uploadBody(t, []uploadPart{file})
				assert.Equal(t, "userU", authThroughUpload(t, route.path, route.guard, ct, body,
					map[string]string{"Authorization": "Bearer uploadtokenAAAAA"}))
			})
		})
	}
}

// ParseMultipartUpload answers two "i" fields without a bearer token with
// upstream's bare 400, and leaves requests RequireMultipartFile did not scan
// alone.
func TestParseMultipartUpload_DuplicateToken(t *testing.T) {
	file := uploadPart{name: "file", value: "hello", file: true}
	run := func(t *testing.T, parts []uploadPart, bearer bool) int {
		t.Helper()
		ct, body := uploadBody(t, parts)
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/x", body)
		req.Header.Set(echo.HeaderContentType, ct)
		if bearer {
			req.Header.Set("Authorization", "Bearer x")
		}
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		c.SetPath(uploadRoute)
		require.NoError(t, RequireMultipartFile(uploadRoute)(ParseMultipartUpload()(func(c *echo.Context) error {
			return c.NoContent(http.StatusOK)
		}))(c))
		return rec.Code
	}
	assert.Equal(t, http.StatusBadRequest, run(t, []uploadPart{{name: "i", value: "a"}, file, {name: "i", value: "b"}}, false))
	assert.Equal(t, http.StatusOK, run(t, []uploadPart{{name: "i", value: "a"}, file, {name: "i", value: "b"}}, true))
	assert.Equal(t, http.StatusOK, run(t, []uploadPart{{name: "i", value: "a"}, file}, false))

	t.Run("not scanned", func(t *testing.T) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		require.NoError(t, w.WriteField("x", "1"))
		require.NoError(t, w.Close())
		e := echo.New()
		req := httptest.NewRequest(http.MethodPost, "/x", &buf)
		req.Header.Set(echo.HeaderContentType, w.FormDataContentType())
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		ran := false
		require.NoError(t, ParseMultipartUpload()(func(c *echo.Context) error {
			ran = true
			return nil
		})(c))
		assert.True(t, ran)
	})
}

// Fields before the file that break upstream's limits are answered with the
// bare 413 before authentication, without the next handler running.
func TestRequireMultipartFile_PrefixLimitsBeforeAuth(t *testing.T) {
	file := uploadPart{name: "file", value: "hello", file: true}
	for _, tc := range []struct {
		name  string
		parts []uploadPart
	}{
		{"17 fields", append(fields(multipartMaxFields+1, 1), file)},
		{"a field over 16KiB", append(fields(1, multipartMaxFieldSize+1), file)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ct, body := uploadBody(t, tc.parts)
			e := echo.New()
			req := httptest.NewRequest(http.MethodPost, "/x", body)
			req.Header.Set(echo.HeaderContentType, ct)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.SetPath(uploadRoute)
			ran := false
			require.NoError(t, RequireMultipartFile(uploadRoute)(func(c *echo.Context) error {
				ran = true
				return nil
			})(c))
			assert.False(t, ran)
			assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			assert.Empty(t, rec.Body.String())
		})
	}
}

// What is not a field (a long preamble, a large part header) counts against
// the bytes read before the file too: the scan stops at
// multipartPrefixMaxBytes with the bare 413 instead of buffering the body.
func TestRequireMultipartFile_BoundsTheBytesBeforeTheFile(t *testing.T) {
	const boundary = "xBOUNDARYx"
	fileTail := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.bin\"\r\n\r\nhello\r\n--" + boundary + "--\r\n"
	for _, tc := range []struct {
		name string
		head string
	}{
		{"long preamble", strings.Repeat("junk line\r\n", 8<<20/11)},
		{"large part header", "--" + boundary + "\r\nContent-Disposition: form-data; name=\"x\"\r\n" +
			strings.Repeat("X-Pad: "+strings.Repeat("a", 1000)+"\r\n", 4<<10) + "\r\nv\r\n"},
		// 上限が header のキーの途中で切れる形 (行の長さで位置をずらす)。
		{"limit inside a header key", "--" + boundary + "\r\nContent-Disposition: form-data; name=\"x\"\r\n" +
			strings.Repeat("X-Padding-Long-Key-"+strings.Repeat("k", 2000)+": v\r\n", 4<<10) + "\r\nv\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &countingReader{r: strings.NewReader(tc.head + fileTail)}
			e := echo.New()
			req := httptest.NewRequest(http.MethodPost, "/x", body)
			req.Header.Set(echo.HeaderContentType, "multipart/form-data; boundary="+boundary)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.SetPath(uploadRoute)
			ran := false
			require.NoError(t, RequireMultipartFile(uploadRoute)(func(c *echo.Context) error {
				ran = true
				return nil
			})(c))
			assert.False(t, ran)
			assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			assert.Empty(t, rec.Body.String())
			assert.LessOrEqual(t, body.n, multipartPrefixMaxBytes+(64<<10), "the scan must stop near the limit")
		})
	}
}
