package translate

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
)

func TestMetaSettings(t *testing.T) {
	s := func(v string) *string { return &v }
	assert.Equal(t, Settings{}, MetaSettings(&model.Meta{}))
	assert.Equal(t, Settings{Engine: "Libretranslate", DeepLAuthKey: "k", DeepLIsPro: true, LibreTranslateEndpoint: "http://lt", LibreTranslateAPIKey: "a"},
		MetaSettings(&model.Meta{TranslatorType: s("Libretranslate"), DeeplAuthKey: s("k"), DeeplIsPro: true, LibreTranslateEndPoint: s("http://lt"), LibreTranslateAPIKey: s("a")}))
}
