package admin_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// 受け口のサーバーで拒否する一覧を update-meta で受けて揃えて保存し、admin/meta で
// 返す (#4448)。空行・前後の空白・末尾の . ・大文字・重複は揃える。
func TestUpdateMeta_BannedEmailMxHosts(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	rec := doPost(h.UpdateMeta, `{"bannedEmailMxHosts":[" MX.Example. ","","mx.example","recv.other.example"]}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, model.StringArray{"mx.example", "recv.other.example"}, metaRepo.Meta.BannedEmailMxHosts)

	rec = doPost(h.AdminMeta, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, []any{"mx.example", "recv.other.example"}, got["bannedEmailMxHosts"])

	rec = doPost(h.UpdateMeta, `{"bannedEmailMxHosts":null}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.Empty(t, metaRepo.Meta.BannedEmailMxHosts)
	rec = doPost(h.AdminMeta, `{}`, adminUser)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, []any{}, got["bannedEmailMxHosts"], "空なら [] (null にしない)")
}

// ホスト名になりえない値と多すぎる一覧は、保存せずに専用のエラーで断る (管理画面に
// どの行が悪いかを出すため)。配列でないものは INVALID_PARAM (宣言が弾く形)。
func TestUpdateMeta_BannedEmailMxHostsRejectsBadEntries(t *testing.T) {
	many := make([]string, 1001)
	for i := range many {
		many[i] = fmt.Sprintf("h%d.example", i)
	}
	tooMany, _ := json.Marshal(map[string]any{"bannedEmailMxHosts": many})
	for body, code := range map[string]string{
		`{"bannedEmailMxHosts":["user@mx.example"]}`: "INVALID_BANNED_EMAIL_MX_HOST",
		`{"bannedEmailMxHosts":["mx example"]}`:      "INVALID_BANNED_EMAIL_MX_HOST",
		`{"bannedEmailMxHosts":"mx.example"}`:        "INVALID_PARAM",
		`{"bannedEmailMxHosts":[1]}`:                 "INVALID_PARAM",
		string(tooMany):                              "INVALID_BANNED_EMAIL_MX_HOST",
	} {
		h, _, metaRepo, _ := newTestHandler(t)
		metaRepo.Meta.BannedEmailMxHosts = model.StringArray{"keep.example"}
		rec := doPost(h.UpdateMeta, body, nil)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Contains(t, rec.Body.String(), `"code":"`+code+`"`, body)
		assert.Equal(t, model.StringArray{"keep.example"}, metaRepo.Meta.BannedEmailMxHosts, "断ったのに書き換えた")
	}
}
