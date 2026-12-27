// Package translate provides note translation via external APIs: DeepL
// (Free and Pro) and LibreTranslate (#4505).
package translate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/elythia-network/elythia/internal/safehttp"
)

var (
	ErrNotConfigured = errors.New("translate: translator not configured")
	ErrRequestFailed = errors.New("translate: request failed")
	ErrNoResult      = errors.New("translate: no translation result")
	// ErrSettingsUnavailable means the translator settings could not be read
	// (e.g. the meta row). DeepL への要求の失敗 (ErrRequestFailed) と分ける。
	ErrSettingsUnavailable = errors.New("translate: settings unavailable")
)

const (
	deeplFreeURL = "https://api-free.deepl.com/v2/translate"
	deeplProURL  = "https://api.deepl.com/v2/translate"
)

// DeepLClient translates text via the DeepL API.
type DeepLClient struct {
	authKey string
	apiURL  string
	client  *http.Client
}

// NewDeepL creates a DeepL translator. isPro selects the Pro endpoint.
//
// client は production では SSRF-safe transport + forward proxy 経由の
// outbound client を渡す (#638)。nil のときは http.DefaultClient に
// フォールバックするが、本番経路では使わないこと (origin IP が DeepL に
// 直接漏れる)。
func NewDeepL(authKey string, isPro bool, client *http.Client) *DeepLClient {
	apiURL := deeplFreeURL
	if isPro {
		apiURL = deeplProURL
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &DeepLClient{authKey: authKey, apiURL: apiURL, client: client}
}

// Translator translates note text. *DeepLClient, *LibreTranslateClient and
// *MetaTranslator implement it.
type Translator interface {
	Translate(ctx context.Context, text, targetLang string) (*TranslateResult, error)
}

// EngineLibreTranslate is the meta.translatorType that selects LibreTranslate
// (#4505), compared ignoring case. CherryPick と同じく小文字で保存し、大文字・小文字を
// 区別せずに比べる (古い CherryPick は "Libretranslate" と書いていた)。
const EngineLibreTranslate = "libretranslate"

// Settings are the translator settings in meta.
type Settings struct {
	// Engine is meta.translatorType. Only EngineLibreTranslate (in any case)
	// selects LibreTranslate; anything else (null, "deepl", the other engines
	// of CherryPick) uses DeepL as before.
	Engine                 string
	DeepLAuthKey           string
	DeepLIsPro             bool
	LibreTranslateEndpoint string
	LibreTranslateAPIKey   string
}

// UsesLibreTranslate reports whether LibreTranslate is the selected engine.
func (s Settings) UsesLibreTranslate() bool {
	return strings.EqualFold(s.Engine, EngineLibreTranslate)
}

// Available reports whether the selected engine is set up: a DeepL key, or a
// LibreTranslate endpoint (its API key is optional).
func (s Settings) Available() bool {
	if s.UsesLibreTranslate() {
		return s.LibreTranslateEndpoint != ""
	}
	return s.DeepLAuthKey != ""
}

// SettingsFunc returns the current translator settings.
type SettingsFunc func() (Settings, error)

// MetaTranslator is a translator that reads its settings on every call, so
// changes in the admin settings apply without rebuilding the server (#3663).
//
// 起動時の値で翻訳器を作ると、キーを入れても外しても Pro やエンジンを切り替えても、
// プロセスか世代を作り直すまで変わらなかった。本家は `meta` を
// `metaUpdated` で差し替え、翻訳のたびにそこから読む。ここでは settings に
// meta のキャッシュ (metaUpdated で捨てられる) を読む関数を渡す。
type MetaTranslator struct {
	settings    SettingsFunc
	deeplClient *http.Client
	libreClient *http.Client
	freeURL     string
	proURL      string
}

// NewMetaTranslator creates a translator that resolves the settings per call.
// deeplClient と libreClient は、本番では SSRF-safe な outbound client を渡す。
// libreClient は、設定で許した内部の宛先へだけ直接つなぐ経路を重ねたもの (#4505)。
func NewMetaTranslator(settings SettingsFunc, deeplClient, libreClient *http.Client) *MetaTranslator {
	if deeplClient == nil {
		deeplClient = http.DefaultClient
	}
	if libreClient == nil {
		libreClient = deeplClient
	}
	return &MetaTranslator{settings: settings, deeplClient: deeplClient, libreClient: libreClient, freeURL: deeplFreeURL, proURL: deeplProURL}
}

// Configured reports whether the selected engine is currently set up. err is
// ErrSettingsUnavailable when the settings could not be read.
func (m *MetaTranslator) Configured() (bool, error) {
	s, err := m.settings()
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrSettingsUnavailable, err)
	}
	return s.Available(), nil
}

// Translate reads the current settings and translates text with the selected
// engine. It returns ErrNotConfigured when that engine is not set up.
func (m *MetaTranslator) Translate(ctx context.Context, text, targetLang string) (*TranslateResult, error) {
	s, err := m.settings()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSettingsUnavailable, err)
	}
	if !s.Available() {
		return nil, ErrNotConfigured
	}
	if s.UsesLibreTranslate() {
		return NewLibreTranslate(s.LibreTranslateEndpoint, s.LibreTranslateAPIKey, m.libreClient).Translate(ctx, text, targetLang)
	}
	apiURL := m.freeURL
	if s.DeepLIsPro {
		apiURL = m.proURL
	}
	return NewDeepLWithClient(s.DeepLAuthKey, apiURL, m.deeplClient).Translate(ctx, text, targetLang)
}

// NewDeepLWithClient allows injecting a custom http.Client (for tests).
func NewDeepLWithClient(authKey, apiURL string, client *http.Client) *DeepLClient {
	return &DeepLClient{authKey: authKey, apiURL: apiURL, client: client}
}

type deeplResponse struct {
	Translations []struct {
		DetectedSourceLanguage string `json:"detected_source_language"`
		Text                   string `json:"text"`
	} `json:"translations"`
}

// traditionalChineseRe matches the language tags written in traditional Chinese.
var traditionalChineseRe = regexp.MustCompile(`(?i)^zh-(hant|tw|hk|mo)\b`)

// TranslateResult holds a single translation result.
type TranslateResult struct {
	SourceLang string `json:"sourceLang"`
	Text       string `json:"text"`
}

// Translate sends text to DeepL and returns the translated text.
func (c *DeepLClient) Translate(ctx context.Context, text, targetLang string) (*TranslateResult, error) {
	// 本家は `targetLang.split('-')[0]` で地域の部分を落としてから送る (#3369)。
	// 同梱の frontend は `ja-JP` のような地域付きの言語を送るので、そのまま送ると
	// DeepL が受けない target_lang になる。
	// 繁体字だけは `ZH-HANT` で送る (本家 2026.12.1)。`ZH` は簡体字になる。
	if traditionalChineseRe.MatchString(targetLang) {
		targetLang = "ZH-HANT"
	} else if i := strings.IndexByte(targetLang, '-'); i >= 0 {
		targetLang = targetLang[:i]
	}
	body := url.Values{
		"text":        {text},
		"target_lang": {strings.ToUpper(targetLang)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL,
		strings.NewReader(body.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFailed, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "DeepL-Auth-Key "+c.authKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFailed, err)
	}
	defer resp.Body.Close()

	// status check を body 読込より先に行う。non-200 で body が巨大だと
	// ReadAllLimit が ErrResponseTooLarge を返して status 情報が error
	// message に出ず debug が難しくなるため (#404 Devin 指摘)。
	if resp.StatusCode != http.StatusOK {
		// error body は full に読まず 8 KiB snippet だけ引いてメッセージに含める。
		// io.LimitReader は cap 超過時に error を返さずに切り詰めるので、
		// 8 KiB 超のbodyでも先頭snippetが確実に取れる (ReadAllLimitだと
		// 超過時に nil を返してしまう、Devin指摘)。
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		return nil, fmt.Errorf("%w: status %d: %s", ErrRequestFailed, resp.StatusCode, string(snippet))
	}

	data, err := safehttp.ReadAllLimit(resp.Body, safehttp.DefaultThirdPartyAPILimit)
	if err != nil {
		return nil, fmt.Errorf("%w: read body: %v", ErrRequestFailed, err)
	}

	var result deeplResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("%w: parse: %v", ErrRequestFailed, err)
	}
	if len(result.Translations) == 0 {
		return nil, ErrNoResult
	}
	return &TranslateResult{
		SourceLang: strings.ToLower(result.Translations[0].DetectedSourceLanguage),
		Text:       result.Translations[0].Text,
	}, nil
}
