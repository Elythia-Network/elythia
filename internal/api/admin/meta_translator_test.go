package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/metasecret"
)

// 翻訳のエンジンと LibreTranslate の設定を update-meta で書ける (#4505)。空文字は null、
// 接続先の前後の空白は落とす。
func TestUpdateMeta_TranslatorSettings(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	rec := doPost(h.UpdateMeta, `{"translatorType":"Libretranslate","libreTranslateEndPoint":" http://lt.internal:5000/ ","libreTranslateApiKey":"k"}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.NotNil(t, metaRepo.Meta.TranslatorType)
	// CherryPick と同じく小文字で保存する
	assert.Equal(t, "libretranslate", *metaRepo.Meta.TranslatorType)
	require.NotNil(t, metaRepo.Meta.LibreTranslateEndPoint)
	assert.Equal(t, "http://lt.internal:5000/", *metaRepo.Meta.LibreTranslateEndPoint)
	require.NotNil(t, metaRepo.Meta.LibreTranslateAPIKey)
	assert.Equal(t, "k", *metaRepo.Meta.LibreTranslateAPIKey)

	rec = doPost(h.UpdateMeta, `{"translatorType":"","libreTranslateEndPoint":"  ","libreTranslateApiKey":""}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Nil(t, metaRepo.Meta.TranslatorType)
	assert.Nil(t, metaRepo.Meta.LibreTranslateEndPoint)
	assert.Nil(t, metaRepo.Meta.LibreTranslateAPIKey)

	rec = doPost(h.UpdateMeta, `{"translatorType":"DeepL","libreTranslateEndPoint":null}`, adminUser)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, "deepl", *metaRepo.Meta.TranslatorType)
}

func TestUpdateMeta_TranslatorSettingsRejected(t *testing.T) {
	for _, body := range []string{
		`{"translatorType":"ctav3"}`,
		`{"translatorType":"libre translate"}`,
		`{"translatorType":1}`,
		`{"libreTranslateEndPoint":"ftp://lt.internal"}`,
		`{"libreTranslateEndPoint":"lt.internal:5000"}`,
		`{"libreTranslateEndPoint":"http://lt.internal/?q=1"}`,
		`{"libreTranslateEndPoint":"http://lt.internal/?"}`,
		`{"libreTranslateEndPoint":"http://lt.internal/#"}`,
		`{"libreTranslateEndPoint":"http://lt.internal/#x"}`,
		`{"libreTranslateEndPoint":"http:///translate"}`,
		`{"libreTranslateEndPoint":"https://user:pass@lt.internal"}`,
		`{"libreTranslateEndPoint":"https://user@lt.internal"}`,
		`{"libreTranslateEndPoint":"https://@lt.internal"}`,
		`{"libreTranslateEndPoint":true}`,
		`{"libreTranslateApiKey":1}`,
	} {
		h, _, metaRepo, _ := newTestHandler(t)
		rec := doPost(h.UpdateMeta, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Contains(t, rec.Body.String(), "INVALID_PARAM", body)
		assert.Nil(t, metaRepo.Meta.TranslatorType, body)
		assert.Nil(t, metaRepo.Meta.LibreTranslateEndPoint, body)
	}
}

// admin/meta は設定を返し、APIキーは伏せる。translatorAvailable は選んだエンジンで決める
func TestAdminMeta_TranslatorSettings(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	str := func(s string) *string { return &s }
	read := func() map[string]any {
		rec := doPost(h.AdminMeta, `{}`, adminUser)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		return got
	}

	got := read()
	assert.Nil(t, got["translatorType"])
	assert.Nil(t, got["libreTranslateEndPoint"])
	assert.Equal(t, false, got["translatorAvailable"])
	assert.Equal(t, false, got["hasLibreTranslateApiKey"])

	metaRepo.Meta.TranslatorType = str("Libretranslate")
	metaRepo.Meta.DeeplAuthKey = str("deepl-key")
	got = read()
	// LibreTranslate を選ぶと、DeepL の鍵があっても接続先が無ければ使えない
	assert.Equal(t, false, got["translatorAvailable"])

	metaRepo.Meta.LibreTranslateEndPoint = str("http://lt.internal:5000")
	metaRepo.Meta.LibreTranslateAPIKey = str("plain-lt-key")
	got = read()
	assert.Equal(t, true, got["translatorAvailable"])
	assert.Equal(t, "Libretranslate", got["translatorType"])
	assert.Equal(t, "http://lt.internal:5000", got["libreTranslateEndPoint"])
	assert.Equal(t, metasecret.Placeholder, got["libreTranslateApiKey"])
	assert.Equal(t, true, got["hasLibreTranslateApiKey"])
	assert.NotContains(t, rec2string(t, h), "plain-lt-key")

	// それ以外の値 (CherryPick の ctav3 など) は今までどおり DeepL の鍵で決める
	metaRepo.Meta.TranslatorType = str("ctav3")
	assert.Equal(t, true, read()["translatorAvailable"])
}

func rec2string(t *testing.T, h *apiadmin.Handler) string {
	t.Helper()
	return doPost(h.AdminMeta, `{}`, adminUser).Body.String()
}
