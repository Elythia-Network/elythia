package middleware

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"sync"
)

// Limits on the non-file parts of an upload (drive/files/create), the same as
// upstream: at most multipartMaxFields fields of multipartMaxFieldSize bytes
// each, and one file.
const (
	multipartMaxFields    = 16
	multipartMaxFieldSize = 16 << 10
)

// errMultipartLimit is the error a body read fails with once the parts break
// the limits.
var errMultipartLimit = errors.New("multipart: too many or too large parts")

// partChecker parses a copy of a multipart body as it is read and stops the
// read once the parts break the limits.
//
// 本体の読み込みは標準の ParseMultipartForm に任せ (ハンドラは c.FormFile で
// その結果を読む)、同じバイト列を pipe で検査役へ流す。ParseMultipartForm は
// ファイル以外の値を maxMemory + 10MiB まで、パートを 1000 件まで抱えるので、
// それより手前で止める。ファイルの後に送られた欄も、読み込みが同じ body を最後
// まで読むので数える。
type partChecker struct {
	pr   *io.PipeReader
	pw   *io.PipeWriter
	done chan struct{}
	// req and body restore the request body once the check is over.
	req  *http.Request
	body io.ReadCloser

	mu  sync.Mutex
	err error
}

// checkMultipartParts replaces req.Body with a reader that feeds the checker
// and returns the checker.
func checkMultipartParts(req *http.Request, boundary string) *partChecker {
	pr, pw := io.Pipe()
	pc := &partChecker{pr: pr, pw: pw, done: make(chan struct{}), req: req, body: req.Body}
	req.Body = &checkedBody{body: req.Body, pc: pc}
	go pc.run(boundary)
	return pc
}

func (pc *partChecker) run(boundary string) {
	defer close(pc.done)
	err := checkParts(multipart.NewReader(pc.pr, boundary))
	if errors.Is(err, errMultipartLimit) {
		pc.mu.Lock()
		pc.err = err
		pc.mu.Unlock()
		_ = pc.pr.CloseWithError(err)
		return
	}
	// 形の誤りは ParseMultipartForm が同じく見つけて 400 にする。ここは上限だけを
	// 見るので、残りは読み捨てて書き手を止めない。
	_, _ = io.Copy(io.Discard, pc.pr)
}

// checkParts reads the parts of r and returns errMultipartLimit when there are
// more than multipartMaxFields fields, a field larger than
// multipartMaxFieldSize, or more than one file.
func checkParts(r *multipart.Reader) error {
	fields, files := 0, 0
	for {
		part, err := r.NextPart()
		if err != nil {
			return err
		}
		if part.FileName() != "" {
			files++
			if files > 1 {
				return errMultipartLimit
			}
			if _, err := io.Copy(io.Discard, part); err != nil {
				return err
			}
			continue
		}
		fields++
		if fields > multipartMaxFields {
			return errMultipartLimit
		}
		n, err := io.Copy(io.Discard, io.LimitReader(part, multipartMaxFieldSize+1))
		if err != nil {
			return err
		}
		if n > multipartMaxFieldSize {
			return errMultipartLimit
		}
	}
}

// finish waits for the checker after the body has been read, restores the
// request body, and reports whether the parts broke the limits.
func (pc *partChecker) finish() bool {
	_ = pc.pw.Close()
	<-pc.done
	// 検査の後に body を読む処理があっても、閉じた pipe へ書かないように戻す。
	pc.req.Body = pc.body
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.err != nil
}

// checkedBody copies what is read from body to the checker.
type checkedBody struct {
	body io.ReadCloser
	pc   *partChecker
}

func (b *checkedBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		if _, werr := b.pc.pw.Write(p[:n]); werr != nil {
			return n, werr
		}
	}
	return n, err
}

func (b *checkedBody) Close() error {
	_ = b.pc.pw.Close()
	return b.body.Close()
}
