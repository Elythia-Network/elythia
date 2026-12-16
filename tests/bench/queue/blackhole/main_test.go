package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func call(t *testing.T, h http.Handler, method, target string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader("{}")))
	body, err := io.ReadAll(rec.Body)
	require.NoError(t, err)
	return rec.Code, string(body)
}

// POST を数え、何件目がいつ届いたかを返す。reset で 0 に戻る (#4455)。
func TestSink(t *testing.T) {
	clock := time.Unix(1_900_000_000, 0)
	s := newSink(func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	})
	h := s.handler()

	code, _ := call(t, h, http.MethodGet, "/healthz")
	assert.Equal(t, http.StatusOK, code)
	code, body := call(t, h, http.MethodGet, "/stats")
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"hits":0}`, body)

	for range 3 {
		code, _ = call(t, h, http.MethodPost, "/inbox/1")
		assert.Equal(t, http.StatusNoContent, code)
	}
	_, body = call(t, h, http.MethodGet, "/stats")
	assert.JSONEq(t, `{"hits":3}`, body)
	// 配送 (POST) でない要求は数えない
	code, _ = call(t, h, http.MethodGet, "/.well-known/nodeinfo")
	assert.Equal(t, http.StatusNoContent, code)
	_, body = call(t, h, http.MethodGet, "/stats")
	assert.JSONEq(t, `{"hits":3}`, body)
	_, body = call(t, h, http.MethodGet, "/nth?n=1")
	assert.JSONEq(t, `{"at":1900000001000000000}`, body)
	_, body = call(t, h, http.MethodGet, "/nth?n=3")
	assert.JSONEq(t, `{"at":1900000003000000000}`, body)

	// まだ届いていない件数は 404、正の整数でなければ 400
	code, _ = call(t, h, http.MethodGet, "/nth?n=4")
	assert.Equal(t, http.StatusNotFound, code)
	for _, q := range []string{"0", "-1", "x", ""} {
		code, _ = call(t, h, http.MethodGet, "/nth?n="+q)
		assert.Equal(t, http.StatusBadRequest, code, q)
	}

	code, _ = call(t, h, http.MethodPost, "/reset")
	assert.Equal(t, http.StatusNoContent, code)
	_, body = call(t, h, http.MethodGet, "/stats")
	assert.JSONEq(t, `{"hits":0}`, body)
	code, _ = call(t, h, http.MethodGet, "/nth?n=1")
	assert.Equal(t, http.StatusNotFound, code, "reset forgets the arrivals")
	call(t, h, http.MethodPost, "/inbox/2")
	_, body = call(t, h, http.MethodGet, "/nth?n=1")
	assert.JSONEq(t, `{"at":1900000004000000000}`, body, "counting starts over after a reset")
}

// run は -addr の address で、受け口の handler を待ち受けに渡す。
func TestRun(t *testing.T) {
	var got *http.Server
	require.NoError(t, run([]string{"-addr", "127.0.0.1:1234"}, func(s *http.Server) error {
		got = s
		return nil
	}))
	require.NotNil(t, got)
	assert.Equal(t, "127.0.0.1:1234", got.Addr)
	code, _ := call(t, got.Handler, http.MethodPost, "/inbox/1")
	assert.Equal(t, http.StatusNoContent, code)

	// -h は何もせずに終わり、知らない flag は誤りにする
	require.NoError(t, run([]string{"-h"}, func(*http.Server) error { t.Fatal("listen was called for -h"); return nil }))
	assert.Error(t, run([]string{"-nope"}, func(*http.Server) error { return nil }))

	// 待ち受けの誤りは fatalf に渡し、閉じたときの ErrServerClosed は渡さない
	var fatal string
	fatalf := func(format string, args ...any) { fatal = fmt.Sprintf(format, args...) }
	runAndExit(nil, func(*http.Server) error { return errors.New("bind failed") }, fatalf)
	assert.Equal(t, "serve: bind failed", fatal)
	fatal = ""
	runAndExit(nil, func(*http.Server) error { return http.ErrServerClosed }, fatalf)
	assert.Empty(t, fatal)
}
