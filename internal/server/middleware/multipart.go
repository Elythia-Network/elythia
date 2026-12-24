package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/elythia-network/elythia/internal/api/apierr"
	"github.com/labstack/echo/v5"
)

// multipartMaxMemory is the in-memory budget for parsing a multipart body,
// the same value net/http's FormFile / FormValue (and so echo's c.FormFile)
// use, so the form parsed here is the one they reuse instead of parsing the
// body a second time.
const multipartMaxMemory = 32 << 20

// RequireMultipartFile answers, for a POST to one of routes (route patterns
// as c.Path() reports them), a request that carries no multipart file with
// upstream's bare 400: status 400, no body, no Content-Type.
//
// Upstream registers its requireFile endpoints (drive/files/create) on a
// separate path that reads the multipart parts in order
// (ApiCallService.ts handleMultipartRequest) and replies `reply.code(400);
// reply.send()` when that throws (not multipart/form-data, an unreadable
// multipart body) or ends before a file part. That runs before the token is
// checked, so the answer is the same with a missing, invalid or valid token.
// Install it as a global middleware ahead of the auth middleware.
//
// Only the parts before the first file part are read here; the token is the
// "i" field among them (see scanMultipartPrefix). The file and what follows
// it are read by ParseMultipartUpload once the request is authenticated.
// Fields before the file that break the limits are answered with upstream's
// bare 413.
//
// A body Fastify's JSON parser rejects (empty, not valid JSON, prototype
// poisoning) is passed on so JSONBodyParse answers it with Fastify's
// FST_ERR_CTP_* envelope: Fastify parses the body before the handler runs.
// A body-limit error from reading the body (BodyLimitByPath's 413) is
// returned as is.
//
// The response carries upstream's `Cache-Control: private, max-age=0,
// must-revalidate` (ApiServerService's onRequest hook), which the /api
// group would otherwise add after this middleware has answered.
func RequireMultipartFile(routes ...string) echo.MiddlewareFunc {
	want := make(map[string]bool, len(routes))
	for _, r := range routes {
		want[r] = true
	}
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			req := c.Request()
			if req.Method != http.MethodPost || !want[c.Path()] {
				return next(c)
			}
			ct := req.Header.Get(echo.HeaderContentType)
			switch {
			case isMultipartFormData(ct):
				_, params, perr := mime.ParseMediaType(ct)
				if perr != nil || params["boundary"] == "" {
					break
				}
				prefix, err := scanMultipartPrefix(req, params["boundary"])
				if errors.Is(err, errMultipartLimit) {
					c.Response().Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
					return c.NoContent(http.StatusRequestEntityTooLarge)
				}
				if he := apierr.HTTPStatusError(err); he != nil {
					return he
				}
				if err == nil && prefix.file {
					c.Set(multipartPrefixKey, prefix)
					return next(c)
				}
			case IsJSONContentType(ct):
				body, err := io.ReadAll(req.Body)
				if err != nil {
					if he := apierr.HTTPStatusError(err); he != nil {
						return he
					}
					// 読み切れなかった body は JSONBodyParse と同じく
					// FST_ERR_CTP_INVALID_JSON_BODY で返す (読んだ分は戻せない)。
					return c.JSON(http.StatusBadRequest, errInvalidJSONBody)
				}
				req.Body = io.NopCloser(bytes.NewReader(body))
				if jsonParserRejects(body) {
					return next(c)
				}
			}
			c.Response().Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
			return c.NoContent(http.StatusBadRequest)
		}
	}
}

// ParseMultipartUpload reads the whole multipart body of an upload that
// RequireMultipartFile let through, after the route's authentication, rate
// limit and scope checks.
//
// 認証の前にはファイルより前の欄しか読まないので、ファイルとその後ろはここで
// 読む。欄の数と大きさ、ファイルの数は読みながら検査し、超えたら本家と同じく
// 本文の無い 413 を返す (本家もファイルを書き出した後でファイルより後ろの欄を
// 数える)。Authorization の Bearer が無いときに`i`が複数あれば、本家と同じく
// 本文の無い 400 にする。
//
// A request RequireMultipartFile did not scan (not multipart, or not an
// upload route) is passed on untouched.
func ParseMultipartUpload() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if _, ok := multipartPrefixToken(c); !ok {
				return next(c)
			}
			req := c.Request()
			var pc *partChecker
			if _, params, perr := mime.ParseMediaType(req.Header.Get(echo.HeaderContentType)); perr == nil && params["boundary"] != "" {
				pc = checkMultipartParts(req, params["boundary"])
			}
			err := req.ParseMultipartForm(multipartMaxMemory)
			if pc != nil && pc.finish() {
				c.Response().Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
				return c.NoContent(http.StatusRequestEntityTooLarge)
			}
			if he := apierr.HTTPStatusError(err); he != nil {
				return he
			}
			if err != nil || !hasMultipartFile(req) ||
				(!strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") && len(req.MultipartForm.Value["i"]) > 1) {
				c.Response().Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
				return c.NoContent(http.StatusBadRequest)
			}
			return next(c)
		}
	}
}

// isMultipartFormData reports whether @fastify/multipart takes the request
// (its content type parser is registered for multipart/form-data only).
func isMultipartFormData(ct string) bool {
	essence, _, err := mime.ParseMediaType(ct)
	if err != nil {
		essence, _, _ = strings.Cut(ct, ";")
		essence = strings.ToLower(strings.TrimSpace(essence))
	}
	return essence == echo.MIMEMultipartForm
}

// hasMultipartFile reports whether the parsed multipart form holds a file
// part under any field name (upstream's request.file() returns the first
// file part whatever its field is called). req.ParseMultipartForm must have
// succeeded.
func hasMultipartFile(req *http.Request) bool {
	for _, fhs := range req.MultipartForm.File {
		if len(fhs) > 0 {
			return true
		}
	}
	return false
}

// jsonParserRejects reports whether Fastify's application/json parser
// rejects body (the cases JSONBodyParse answers with FST_ERR_CTP_*).
func jsonParserRejects(body []byte) bool {
	body = bytes.TrimPrefix(body, utf8BOM)
	return !json.Valid(body) || isPoisonedJSON(body)
}
