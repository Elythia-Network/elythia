package translate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/safehttp"
)

func TestLibreTranslate_SendsAutoDetectAndKey(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/sub/translate", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"translatedText":"こんにちは","detectedLanguage":{"confidence":95,"language":"en"}}`))
	}))
	t.Cleanup(srv.Close)

	res, err := NewLibreTranslate(srv.URL+"/sub//", "secret", srv.Client()).Translate(context.Background(), "Hello", "ja-JP")
	require.NoError(t, err)
	assert.Equal(t, &TranslateResult{SourceLang: "en", Text: "こんにちは"}, res)
	assert.Equal(t, map[string]any{"q": "Hello", "source": "auto", "target": "ja", "format": "text", "api_key": "secret"}, got)
}

func TestLibreTranslate_OmitsEmptyKey(t *testing.T) {
	var raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		_, _ = w.Write([]byte(`{"translatedText":""}`))
	}))
	t.Cleanup(srv.Close)

	res, err := NewLibreTranslate(srv.URL, "", srv.Client()).Translate(context.Background(), "x", "EN")
	require.NoError(t, err)
	// 空の訳は訳として返す (訳が無いのとは分ける)。言語が分からなければ空
	assert.Equal(t, &TranslateResult{SourceLang: "", Text: ""}, res)
	assert.NotContains(t, raw, "api_key")
	assert.Contains(t, raw, `"target":"en"`)
}

func TestLibreTranslate_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
		text   string
	}{
		"status":       {http.StatusForbidden, `{"error":"Invalid API key"}`, ErrRequestFailed, "status 403: {\"error\":\"Invalid API key\"}"},
		"no result":    {http.StatusOK, `{"detectedLanguage":{"language":"en"}}`, ErrNoResult, ""},
		"invalid json": {http.StatusOK, `{`, ErrRequestFailed, "parse"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			_, err := NewLibreTranslate(srv.URL, "k", srv.Client()).Translate(context.Background(), "x", "ja")
			require.ErrorIs(t, err, tc.want)
			assert.Contains(t, err.Error(), tc.text)
		})
	}
}

func TestLibreTranslate_NetworkErrorAndLargeBody(t *testing.T) {
	_, err := NewLibreTranslate("http://127.0.0.1:1", "", nil).Translate(context.Background(), "x", "ja")
	require.ErrorIs(t, err, ErrRequestFailed)

	big := strings.Repeat("a", int(safehttp.DefaultThirdPartyAPILimit)+10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"translatedText":"` + big + `"}`))
	}))
	t.Cleanup(srv.Close)
	_, err = NewLibreTranslate(srv.URL, "", srv.Client()).Translate(context.Background(), "x", "ja")
	require.ErrorIs(t, err, ErrRequestFailed)
	assert.Contains(t, err.Error(), "read body")
}
