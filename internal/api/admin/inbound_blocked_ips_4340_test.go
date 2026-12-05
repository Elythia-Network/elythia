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

// 受信を止める IP を update-meta で受けて正規の形で保存し、admin/meta で返す (#4340)。
func TestUpdateMeta_InboundBlockedIPs(t *testing.T) {
	h, _, metaRepo, _ := newTestHandler(t)
	rec := doPost(h.UpdateMeta, `{"inboundBlockedIps":[" 203.0.113.77/24 ","","2001:DB8::0001","203.0.113.0/24"]}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, model.StringArray{"203.0.113.0/24", "2001:db8::1"}, metaRepo.Meta.InboundBlockedIPs)

	rec = doPost(h.AdminMeta, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, []any{"203.0.113.0/24", "2001:db8::1"}, got["inboundBlockedIps"])

	// null は空の一覧として受ける。
	rec = doPost(h.UpdateMeta, `{"inboundBlockedIps":null}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.Empty(t, metaRepo.Meta.InboundBlockedIPs)
	rec = doPost(h.AdminMeta, `{}`, adminUser)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, []any{}, got["inboundBlockedIps"], "空なら [] (null にしない)")
}

// 読めない値と広すぎる範囲は、保存せずに専用のエラーで断る。配列でないものは
// INVALID_PARAM (宣言が弾く形) (#4340)。
func TestUpdateMeta_InboundBlockedIPsRejectsBadEntries(t *testing.T) {
	for body, code := range map[string]string{
		`{"inboundBlockedIps":["example.com"]}`:              "INVALID_INBOUND_BLOCKED_IP",
		`{"inboundBlockedIps":["203.0.113.7","10.0.0.0/8"]}`: "INVALID_INBOUND_BLOCKED_IP",
		`{"inboundBlockedIps":["2001:db8::/31"]}`:            "INVALID_INBOUND_BLOCKED_IP",
		`{"inboundBlockedIps":"203.0.113.7"}`:                "INVALID_PARAM",
		`{"inboundBlockedIps":[1]}`:                          "INVALID_PARAM",
		tooManyBlockedIPs():                                  "INVALID_INBOUND_BLOCKED_IP",
	} {
		h, _, metaRepo, _ := newTestHandler(t)
		metaRepo.Meta.InboundBlockedIPs = model.StringArray{"198.51.100.1"}
		rec := doPost(h.UpdateMeta, body, nil)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Contains(t, rec.Body.String(), `"code":"`+code+`"`, body)
		assert.Equal(t, model.StringArray{"198.51.100.1"}, metaRepo.Meta.InboundBlockedIPs, "断ったのに書き換えた: %s", body)
	}
}

func tooManyBlockedIPs() string {
	b, _ := json.Marshal(map[string]any{"inboundBlockedIps": func() []string {
		out := make([]string, 0, 1001)
		for i := 0; i <= 1000; i++ {
			out = append(out, fmt.Sprintf("198.51.%d.%d", i/256, i%256))
		}
		return out
	}()})
	return string(b)
}
