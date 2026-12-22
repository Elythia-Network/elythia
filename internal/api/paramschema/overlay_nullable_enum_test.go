package paramschema

import (
	"encoding/json"
	"slices"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Elythia が書く入力の宣言 (重ねる宣言 elythia_overlays.json と、独自のエンドポイントの
// elythia_paramdefs.json) の nullable な列挙にも null を書かせる。書かないと、入力の検査が
// null を列挙で弾き、null で「消す」「戻す」要求が 400 になる (#4505 で translatorType の
// null が断られ、管理画面の設定を元に戻せなかった)。応答の宣言 (apidoc の checkRefs) と
// 同じ規則。
func TestElythiaNullableEnumsContainNull(t *testing.T) {
	var found, bad []string
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			if enum, ok := v["enum"].([]any); ok && v["nullable"] == true {
				found = append(found, path)
				if !slices.Contains(enum, nil) {
					bad = append(bad, path)
				}
			}
			for k, c := range v {
				walk(path+"/"+k, c)
			}
		case []any:
			for _, c := range v {
				walk(path+"/[]", c)
			}
		}
	}
	for name, raw := range map[string][]byte{"overlays": ElythiaOverlays(), "paramdefs": ElythiaParamDefs()} {
		var doc any
		require.NoError(t, json.Unmarshal(raw, &doc))
		walk(name, doc)
	}
	sort.Strings(bad)
	assert.Empty(t, bad, "a nullable enum must contain null")
	// 空振りしないよう、走査が実在する nullable な列挙にたどり着いていることを見る
	// (書いた時点で 4 件。走査が壊れて何も拾わなければ落ちる)
	assert.GreaterOrEqual(t, len(found), 4, "found: %v", found)
	for _, want := range []string{
		"overlays/i/update/x-elythia-properties/followApprovalAction",
		"paramdefs/endpoints/signup-application/register/paramDef/properties/federationStatus",
	} {
		assert.Contains(t, found, want)
	}
}
