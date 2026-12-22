package translate

import "github.com/elythia-network/elythia/internal/model"

// MetaSettings reads the translator settings of meta.
func MetaSettings(m *model.Meta) Settings {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return Settings{
		Engine:                 str(m.TranslatorType),
		DeepLAuthKey:           str(m.DeeplAuthKey),
		DeepLIsPro:             m.DeeplIsPro,
		LibreTranslateEndpoint: str(m.LibreTranslateEndPoint),
		LibreTranslateAPIKey:   str(m.LibreTranslateAPIKey),
	}
}
