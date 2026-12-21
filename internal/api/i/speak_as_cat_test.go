package i

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// 猫でも「にゃ」化しない設定を i/update で切り替え、応答 (MeDetailed) の speakAsCat に
// 返す (#4499)。本人の応答には既定 (true) でも出す。
func TestUpdate_SpeakAsCat(t *testing.T) {
	h, repo, _, _ := newTestHandler(t)
	user := &model.User{ID: "user1", Username: "user1", IsCat: true, AvatarDecorations: datatypes.JSON([]byte("[]"))}
	repo.Users["user1"] = user

	rec := post(h.Update, `{"speakAsCat":false}`, user)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.True(t, repo.Users["user1"].NoSpeakAsCat, "speakAsCat: false で「にゃ」化しない設定を保存すること")
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, false, body["speakAsCat"])
	assert.Equal(t, true, body["isCat"], "耳 (isCat) はそのまま")

	rec = post(h.Update, `{"name":"x"}`, user)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.True(t, repo.Users["user1"].NoSpeakAsCat, "speakAsCat を送らなければ変えないこと")

	rec = post(h.Update, `{"speakAsCat":true}`, user)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.False(t, repo.Users["user1"].NoSpeakAsCat)
	body = nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, true, body["speakAsCat"], "本人には既定でも返すこと ($i に古い false を残さない)")
}
