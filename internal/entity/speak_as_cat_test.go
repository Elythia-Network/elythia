package entity

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// 他の人から見た応答 (UserLite) には、猫でも「にゃ」化しないときだけ speakAsCat: false を
// 載せ、既定の人の形は本家と同じにする (#4499)。
func TestPackUserLite_SpeakAsCatOnlyWhenOff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		isCat bool
		no    bool
		want  any
		has   bool
	}{
		{"default", true, false, nil, false},
		{"ears only", true, true, false, true},
		// 猫をやめた人は「にゃ」化しないので、設定が残っていても載せない
		{"not a cat", false, true, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &model.User{ID: "u1", Username: "alice", IsCat: tc.isCat, NoSpeakAsCat: tc.no, AvatarDecorations: datatypes.JSON([]byte("[]"))}
			raw, err := json.Marshal(currentPacker().PackUserLite(u))
			require.NoError(t, err)
			var body map[string]any
			require.NoError(t, json.Unmarshal(raw, &body))
			v, ok := body["speakAsCat"]
			assert.Equal(t, tc.has, ok)
			assert.Equal(t, tc.want, v)
			assert.Equal(t, tc.isCat, body["isCat"])
		})
	}
}
