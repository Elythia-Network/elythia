package activitypub

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub/ld"
	"github.com/elythia-network/elythia/internal/model"
)

// 猫でも「にゃ」化しない設定を、Firefish / Sharkey と同じ語 (firefish:speakAsCat) で
// Person に載せる (#4499)。context で語を定義していないと、受け取る側の JSON-LD の
// 処理で別の語になって読めないので、こちらの受信用の context へ compact して確かめる。
func TestRenderPerson_SpeakAsCatSurvivesCompaction(t *testing.T) {
	for _, tc := range []struct {
		name string
		no   bool
		want bool
	}{
		{"cat speech", false, true},
		{"ears only", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRenderer()
			r.SetHost("example.com")
			p := r.RenderPerson(&model.User{ID: "u1", Username: "alice", IsCat: true, NoSpeakAsCat: tc.no}, nil, "PUBKEY", nil)
			AddContext(p)
			raw, err := json.Marshal(p)
			require.NoError(t, err)
			var doc map[string]any
			require.NoError(t, json.Unmarshal(raw, &doc))
			require.Equal(t, tc.want, doc["speakAsCat"], "Person に speakAsCat を載せること")

			// Multikey / Data Integrity の context は受信側の読み込み器が持っていない
			// ので外す。speakAsCat の語はそれらに含まれない
			var ctx []any
			for _, c := range doc["@context"].([]any) {
				if c != MultikeyContextURL && c != DataIntegrityContextURL {
					ctx = append(ctx, c)
				}
			}
			require.Len(t, ctx, len(doc["@context"].([]any))-2)
			doc["@context"] = ctx
			out, err := ld.NewProcessor().Compact(doc, ld.InboxCompactContext())
			require.NoError(t, err)
			assert.Equal(t, tc.want, out["speakAsCat"], "firefish:speakAsCat として読めること")
			assert.Equal(t, true, out["isCat"])
		})
	}
}

// プロフィールの更新で送る Update(Person) でも、外側の context に語を定義する (#4499)。
// 中の Person の context は外すので、外側に無いと compact で speakAsCat が落ちる。
func TestRenderUpdate_SpeakAsCatSurvivesCompaction(t *testing.T) {
	r := newRenderer()
	r.SetHost("example.com")
	p := r.RenderPerson(&model.User{ID: "u1", Username: "alice", IsCat: true, NoSpeakAsCat: true}, nil, "PUBKEY", nil)
	u := r.RenderUpdate(p)
	raw, err := json.Marshal(u)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))

	out, err := ld.NewProcessor().Compact(doc, ld.InboxCompactContext())
	require.NoError(t, err)
	obj, ok := out["object"].(map[string]any)
	require.True(t, ok, "object が Person のまま残ること: %v", out["object"])
	assert.Equal(t, false, obj["speakAsCat"], "Update の中の Person でも firefish:speakAsCat として読めること")
	assert.NotContains(t, obj, "_:speakAsCat")
}
