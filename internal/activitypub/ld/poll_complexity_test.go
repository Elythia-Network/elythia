package ld

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// pollCreate renders a Create(Question) in the shape Misskey sends: every
// choice carries its own vote count Collection, so choices with the same
// count have Collections of the same shape.
func pollCreate(choices int, key string, votes float64) map[string]any {
	ch := make([]any, choices)
	for i := range ch {
		ch[i] = map[string]any{
			"type":    "Note",
			"name":    fmt.Sprintf("choice %d", i),
			"replies": map[string]any{"type": "Collection", "totalItems": votes},
		}
	}
	return activityWith(map[string]any{
		"type":         "Question",
		"id":           "https://remote.example/notes/1",
		"attributedTo": "https://remote.example/users/1",
		"content":      "poll",
		key:            ch,
		"endTime":      "2026-12-12T00:00:00.000Z",
	})
}

// A poll with many choices of the same vote count is accepted (#4401).
func TestNormalize_PollWithManyChoices(t *testing.T) {
	// Misskey は 10 択まで。それより多く出せる実装もあるので 20 択でも確かめる。
	for _, choices := range []int{10, 20} {
		for _, key := range []string{"oneOf", "anyOf"} {
			for _, votes := range []float64{0, 3} {
				doc := pollCreate(choices, key, votes)
				require.NoError(t, CheckComplexity(doc), "%d %s votes=%v", choices, key, votes)
				_, err := NewProcessor().Normalize(doc)
				require.NoError(t, err, "%d %s votes=%v", choices, key, votes)
				// 受信した文書の検証で掛かる、厳しい側の検査も通る。
				require.NoError(t, NewProcessor().CheckStatementsCovered(doc), "%d %s votes=%v", choices, key, votes)
				_, err = NewProcessor().NormalizeStrict(doc)
				require.NoError(t, err, "%d %s votes=%v", choices, key, votes)
			}
		}
	}
	// 自分の投票をリレーへ送るときの署名も通る。
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	_, err = NewProcessor().SignRsaSignature2017(pollCreate(10, "oneOf", 0), rsaPrivPEMPKCS1(t, priv), "https://remote.example/users/1#main-key", time.Now())
	require.NoError(t, err)
}
