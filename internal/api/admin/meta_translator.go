package admin

import (
	"errors"
	"net/url"
	"strings"

	"github.com/elythia-network/elythia/internal/core/translate"
)

// normalizeTranslatorSettings checks the translator fields of update-meta
// (#4505): translatorType is null, "deepl" or "libretranslate" in any case
// (stored in lower case, as CherryPick does), and libreTranslateEndPoint is
// null or an http(s) URL without credentials, a query or a fragment. Empty
// strings become null.
//
// CherryPick の translatorType には ctav3 などもあるが、Elythia が使えるのは DeepL と
// LibreTranslate だけなので、それ以外は書かせない (移した DB に残っている値は、
// 翻訳では DeepL として扱う)。
func normalizeTranslatorSettings(fields map[string]any) error {
	if v, ok := fields["translatorType"]; ok && v != nil {
		s, ok := v.(string)
		if !ok {
			return errors.New("translatorType must be a string or null")
		}
		switch strings.ToLower(s) {
		case "":
			fields["translatorType"] = nil
		case "deepl", translate.EngineLibreTranslate:
			fields["translatorType"] = strings.ToLower(s)
		default:
			return errors.New("translatorType must be one of: deepl, " + translate.EngineLibreTranslate)
		}
	}
	if v, ok := fields["libreTranslateEndPoint"]; ok && v != nil {
		s, ok := v.(string)
		if !ok {
			return errors.New("libreTranslateEndPoint must be a string or null")
		}
		s = strings.TrimSpace(s)
		if s == "" {
			fields["libreTranslateEndPoint"] = nil
			return nil
		}
		u, err := url.Parse(s)
		// 末尾の ? と # も断る (url.Parse は空の問い合わせ・フラグメントとして読み、
		// 後ろに /translate を足すとパスにならない)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || strings.ContainsRune(s, '#') {
			return errors.New("libreTranslateEndPoint must be an http or https URL without a query or a fragment")
		}
		// URL に埋めた資格情報 (user:pass@) は断る。endpoint は伏せ字にしないので
		// admin/meta でそのまま返り、Go のクライアントは Basic 認証として送る。
		// 認証は libreTranslateApiKey で行う。
		if u.User != nil {
			return errors.New("libreTranslateEndPoint must not contain credentials (user:password@); use libreTranslateApiKey")
		}
		fields["libreTranslateEndPoint"] = s
	}
	return nil
}
