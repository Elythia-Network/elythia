package translate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/elythia-network/elythia/internal/safehttp"
)

// LibreTranslateClient translates text via a LibreTranslate server (#4505).
type LibreTranslateClient struct {
	endpoint string
	apiKey   string
	client   *http.Client
}

// NewLibreTranslate creates a LibreTranslate translator. endpoint is the base
// URL of the server (the request goes to <endpoint>/translate); apiKey may be
// empty for servers that do not require one.
func NewLibreTranslate(endpoint, apiKey string, client *http.Client) *LibreTranslateClient {
	if client == nil {
		client = http.DefaultClient
	}
	return &LibreTranslateClient{endpoint: strings.TrimRight(endpoint, "/"), apiKey: apiKey, client: client}
}

type libreTranslateRequest struct {
	Q      string `json:"q"`
	Source string `json:"source"`
	Target string `json:"target"`
	Format string `json:"format"`
	APIKey string `json:"api_key,omitempty"`
}

type libreTranslateResponse struct {
	TranslatedText   *string `json:"translatedText"`
	DetectedLanguage struct {
		Language string `json:"language"`
	} `json:"detectedLanguage"`
}

// Translate sends text to LibreTranslate, detecting the source language.
func (c *LibreTranslateClient) Translate(ctx context.Context, text, targetLang string) (*TranslateResult, error) {
	// DeepL と同じく地域の部分を落とす (CherryPick も targetLang.split('-')[0] で送る)。
	// LibreTranslate の言語は ja / en のような 2 文字が基本
	if i := strings.IndexByte(targetLang, '-'); i >= 0 {
		targetLang = targetLang[:i]
	}
	payload, err := json.Marshal(libreTranslateRequest{Q: text, Source: "auto", Target: strings.ToLower(targetLang), Format: "text", APIKey: c.apiKey})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFailed, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/translate", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFailed, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// エラーの本文は先頭 8 KiB だけをメッセージに入れる (DeepL と同じ)。キーは本文に
		// 返ってこない (LibreTranslate は {"error": "..."} を返す)
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		return nil, fmt.Errorf("%w: status %d: %s", ErrRequestFailed, resp.StatusCode, string(snippet))
	}
	data, err := safehttp.ReadAllLimit(resp.Body, safehttp.DefaultThirdPartyAPILimit)
	if err != nil {
		return nil, fmt.Errorf("%w: read body: %v", ErrRequestFailed, err)
	}
	var result libreTranslateResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("%w: parse: %v", ErrRequestFailed, err)
	}
	if result.TranslatedText == nil {
		return nil, ErrNoResult
	}
	return &TranslateResult{
		SourceLang: strings.ToLower(result.DetectedLanguage.Language),
		Text:       *result.TranslatedText,
	}, nil
}
