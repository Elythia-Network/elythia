package middleware

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"

	"github.com/labstack/echo/v5"
)

// multipartPrefixKey is the echo context key RequireMultipartFile stores the
// scanned prefix of an upload body under, so the auth middleware reads the
// token from it instead of the body.
const multipartPrefixKey = "elythia.multipartPrefix"

// multipartPrefixMaxBytes bounds how much of a body scanMultipartPrefix reads
// before the first file part: the fields allowed before it plus room for the
// boundaries and part headers of every part, the file's included.
const multipartPrefixMaxBytes = (multipartMaxFields+1)*(multipartMaxFieldSize+(4<<10)) + (4 << 10)

// errMultipartPrefixTooLarge is what the reader under a scan returns once
// multipartPrefixMaxBytes are read.
var errMultipartPrefixTooLarge = errors.New("multipart: too much before the file part")

// multipartPrefix is what precedes the first file part of a multipart body.
type multipartPrefix struct {
	// token is the last "i" field before the first file part ("" if none).
	token string
	// file reports whether a file part was reached.
	file bool
}

// scanMultipartPrefix reads the parts of req's multipart body up to the first
// file part and leaves req.Body able to replay everything it read, so a later
// reader sees the body unchanged.
//
// ファイルの中身は読まない。認証より前に走る経路で、未認証の要求にファイルを
// 一時ファイルへ書かせないため。本家も、受信順でファイルより前の`i`だけを認証に
// 使い、認証とレート制限の後でファイルを書き出す (ApiCallService.ts の
// handleMultipartRequest)。ファイルより前の欄は、本家と同じ上限
// (multipartMaxFields・multipartMaxFieldSize) を超えたら errMultipartLimit で止める。
// 最初のboundaryより前の部分やパートのヘッダーは欄の上限に数えられないので、読む
// 量そのものにも上限 (multipartPrefixMaxBytes) を置き、超えたら errMultipartLimit
// にする。戻すための複製も、この範囲で済む。
//
// The returned error is io.EOF when the body ends without a file part,
// errMultipartLimit when the fields before the file break the limits, or the
// error reading the body.
func scanMultipartPrefix(req *http.Request, boundary string) (multipartPrefix, error) {
	var res multipartPrefix
	orig := req.Body
	if orig == nil || orig == http.NoBody {
		return res, io.EOF
	}
	var read bytes.Buffer
	defer func() {
		req.Body = &replayBody{r: io.MultiReader(bytes.NewReader(read.Bytes()), orig), c: orig}
	}()
	lim := &prefixLimitReader{r: orig, n: multipartPrefixMaxBytes}
	mr := multipart.NewReader(io.TeeReader(lim, &read), boundary)
	// 上限で切れた位置によっては、パーサが途中の行を不正なヘッダーとして返す。
	// エラーの種類ではなく、上限まで読み切ったかで判定する。上限ちょうどで本文が
	// 終わる場合も413になるが、ファイルより前がそこまで長い要求は正当なものに無い。
	fail := func(err error) (multipartPrefix, error) {
		if lim.n <= 0 {
			return res, errMultipartLimit
		}
		return res, err
	}
	fields := 0
	for {
		part, err := mr.NextPart()
		if err != nil {
			return fail(err)
		}
		if part.FileName() != "" {
			res.file = true
			return res, nil
		}
		fields++
		if fields > multipartMaxFields {
			return res, errMultipartLimit
		}
		v, err := io.ReadAll(io.LimitReader(part, multipartMaxFieldSize+1))
		if err != nil {
			return fail(err)
		}
		if len(v) > multipartMaxFieldSize {
			return res, errMultipartLimit
		}
		if part.FormName() == "i" {
			res.token = string(v)
		}
	}
}

// multipartPrefixToken returns the token RequireMultipartFile found before
// the file part of an upload, and whether it scanned the request at all.
func multipartPrefixToken(c *echo.Context) (string, bool) {
	p, ok := c.Get(multipartPrefixKey).(multipartPrefix)
	return p.token, ok
}

// multipartTokenFromPrefix scans a multipart request that RequireMultipartFile
// did not (a route other than the upload) for the "i" field before its first
// file part. A body that cannot be read that far authenticates no one.
func multipartTokenFromPrefix(req *http.Request) string {
	_, params, err := mime.ParseMediaType(req.Header.Get(echo.HeaderContentType))
	if err != nil || params["boundary"] == "" {
		return ""
	}
	p, err := scanMultipartPrefix(req, params["boundary"])
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return p.token
}

// prefixLimitReader reads at most n bytes of r, then fails with
// errMultipartPrefixTooLarge instead of io.EOF, so a cut-off body is not
// mistaken for one that ended without a file.
type prefixLimitReader struct {
	r io.Reader
	n int64
}

func (l *prefixLimitReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errMultipartPrefixTooLarge
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, err
}

// replayBody serves the bytes a scan already read, then the rest of the body.
type replayBody struct {
	r io.Reader
	c io.Closer
}

func (b *replayBody) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *replayBody) Close() error { return b.c.Close() }
