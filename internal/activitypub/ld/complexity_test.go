package ld

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// identicalBlankNodes builds n structurally identical blank nodes (no @id,
// same keys, same values) under one property.
func identicalBlankNodes(n int) map[string]any {
	nodes := make([]any, 0, n)
	for i := 0; i < n; i++ {
		nodes = append(nodes, map[string]any{"http://e/v": "same"})
	}
	return map[string]any{
		"@context":   "https://www.w3.org/ns/activitystreams",
		"type":       "Create",
		"id":         "https://attacker.example/activities/1",
		"http://e/l": nodes,
	}
}

// Blank nodes of the same shape are not limited by themselves (#4401): the
// work of the canonicalization is bounded by its budget instead.
func TestCheckComplexity_AcceptsIdenticalBlankNodes(t *testing.T) {
	t.Parallel()

	require.NoError(t, CheckComplexity(identicalBlankNodes(100)))
	_, err := NewProcessor().Normalize(identicalBlankNodes(100))
	require.NoError(t, err)
}

func TestCheckComplexity_RejectsTooManyBlankNodes(t *testing.T) {
	t.Parallel()

	// 総数だけを上限より 1 つ多くする。
	nodes := make([]any, 0, 513)
	for i := 0; i < 513; i++ {
		nodes = append(nodes, map[string]any{"http://e/v": fmt.Sprintf("v%d", i)})
	}
	err := CheckComplexity(map[string]any{"http://e/l": nodes})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrTooComplex))
	require.Contains(t, err.Error(), "blank nodes (limit")
}

func TestCheckComplexity_AcceptsRealisticActivity(t *testing.T) {
	t.Parallel()

	// upstream の受け入れ上限どおりの添付 16 件 + 絵文字タグ 128 件。
	att := make([]any, 0, 16)
	for i := 0; i < 16; i++ {
		att = append(att, map[string]any{
			"type":      "Document",
			"mediaType": "image/png",
			"url":       fmt.Sprintf("https://remote.example/files/%d.png", i),
			"name":      fmt.Sprintf("file-%d", i),
		})
	}
	tags := make([]any, 0, 128)
	for i := 0; i < 128; i++ {
		tags = append(tags, map[string]any{
			"type": "Emoji",
			"id":   fmt.Sprintf("https://remote.example/emojis/%d", i),
			"name": fmt.Sprintf(":e%d:", i),
			"icon": map[string]any{
				"type": "Image",
				"url":  fmt.Sprintf("https://remote.example/e/%d.png", i),
			},
		})
	}
	doc := map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"type":     "Create",
		"id":       "https://remote.example/activities/1",
		"actor":    "https://remote.example/users/a",
		"object": map[string]any{
			"type":       "Note",
			"id":         "https://remote.example/notes/1",
			"content":    "hello",
			"attachment": att,
			"tag":        tags,
		},
	}
	require.NoError(t, CheckComplexity(doc))
}

// 同じ形でも `@id` があれば blank node にならないので数えない。
func TestCheckComplexity_IdentifiedNodesAreNotBlank(t *testing.T) {
	t.Parallel()

	nodes := make([]any, 0, 1024)
	for i := 0; i < 1024; i++ {
		nodes = append(nodes, map[string]any{
			"@id":        "https://remote.example/o/x",
			"http://e/v": "same",
		})
	}
	require.NoError(t, CheckComplexity(map[string]any{"http://e/l": nodes}),
		"nodes carrying an explicit identifier must not be counted as blank nodes")

	// `id` (compact 形) も同じ扱い。総数の上限 (512) を超える数を並べる。
	compact := make([]any, 0, 1024)
	for i := 0; i < 1024; i++ {
		compact = append(compact, map[string]any{
			"id":         "https://remote.example/o/y",
			"http://e/v": "same",
		})
	}
	require.NoError(t, CheckComplexity(map[string]any{"http://e/l": compact}))
}

// **深すぎる入れ子は拒否する (fail-closed)。**
//
// 打ち切って「見なかったことにする」と、payload を 33 段包むだけで他の上限が
// まとめて無効になる。実際そうなっていた — blank node 1000 個を 40 段
// 包むと素通りした。
func TestCheckComplexity_RejectsDeepNesting(t *testing.T) {
	t.Parallel()

	var node any = map[string]any{"http://e/v": "leaf"}
	for i := 0; i < 128; i++ {
		node = map[string]any{"http://e/p": node}
	}
	require.ErrorIs(t, CheckComplexity(node), ErrTooComplex)

	// **包むだけで他の上限を外せないこと。** 中身だけなら総数上限で落ちる形を
	// 40 段包んでも、やはり落ちること。
	inner := make([]any, 0, 1000)
	for i := 0; i < 1000; i++ {
		inner = append(inner, map[string]any{"http://e/v": "same"})
	}
	var wrapped any = inner
	for i := 0; i < 40; i++ {
		wrapped = map[string]any{"http://e/p": wrapped}
	}
	require.ErrorIs(t, CheckComplexity(wrapped), ErrTooComplex,
		"深さで打ち切ると総数の上限が消える")
}

// --- 相互参照する blank node ---
//
// 明示ラベル (`_:b0`) を使うと、blank node 同士が互いを参照する形を小さな
// 文書で作れる。ラベルの数は見積もりで安く弾く。

// cliqueDoc builds n mutually-referencing blank nodes.
func cliqueDoc(n int, bare bool) map[string]any {
	nodes := make([]any, 0, n)
	for i := 0; i < n; i++ {
		refs := make([]any, 0, n)
		for j := 0; j < n; j++ {
			label := "_:b" + strconv.Itoa(j)
			if bare {
				// `@type: "@id"` を宣言した述語の値として直接書く形。
				refs = append(refs, label)
			} else {
				refs = append(refs, map[string]any{"@id": label})
			}
		}
		nodes = append(nodes, map[string]any{"@id": "_:b" + strconv.Itoa(i), "p": refs})
	}
	return map[string]any{
		"@context": map[string]any{"p": map[string]any{"@id": "http://example.com/p", "@type": "@id"}},
		"@graph":   nodes,
	}
}

// **`@id` の値が `_:` で始まるものは IRI ではない。**
//
// identity とみなすと clique の各ノードがまるごとカウントから外れ、**実際の
// 攻撃形が素通りする**。実測では 956 バイトの document (n=7) の正規化に
// 708ms、n=9 で 1m52s かかった。
func TestCheckComplexity_RejectsBlankNodeClique(t *testing.T) {
	t.Parallel()

	for _, bare := range []bool{false, true} {
		name := "id-object"
		if bare {
			name = "bare-label"
		}
		t.Run(name, func(t *testing.T) {
			// 5 は上限 (4) のすぐ上。上限そのものを参照しない。
			require.ErrorIs(t, CheckComplexity(cliqueDoc(5, bare)), ErrTooComplex)
			require.ErrorIs(t, CheckComplexity(cliqueDoc(7, bare)), ErrTooComplex)
		})
	}
}

// 本文にたまたま `_:` の形が現れても通ること (偽陽性の下限)。
func TestCheckComplexity_AllowsFewIncidentalLabels(t *testing.T) {
	t.Parallel()

	require.NoError(t, CheckComplexity(map[string]any{
		"id":      "https://remote.example/notes/1",
		"type":    "Note",
		"content": "<p>_:a と _:b の話</p>",
		"summary": "_:c",
	}))
}

// Normalize が正規化の前に判定を通すこと (これが本体の choke point)。
func TestNormalizeRejectsComplexDocumentBeforeCanonicalizing(t *testing.T) {
	t.Parallel()

	// **値が全て異なるノードで「総数超過」を作る。** 一意なノードは順列の列挙が
	// 起きないので、判定を外す変異のときも正規化が有限時間で終わる (= assert で
	// 落ちる)。
	nodes := make([]any, 0, 513)
	for i := 0; i < 513; i++ {
		nodes = append(nodes, map[string]any{"http://e/v": fmt.Sprintf("v%d", i)})
	}
	doc := map[string]any{
		"@context":   "https://www.w3.org/ns/activitystreams",
		"type":       "Create",
		"id":         "https://attacker.example/activities/1",
		"http://e/l": nodes,
	}

	p := NewProcessor()
	_, err := p.Normalize(doc)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrTooComplex),
		"Normalize must reject before handing the document to the canonicalizer")
}

// 正当な document は Normalize を通って n-quads になること。
func TestNormalizeAcceptsOrdinaryDocument(t *testing.T) {
	t.Parallel()

	p := NewProcessor()
	out, err := p.Normalize(map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"type":     "Create",
		"id":       "https://remote.example/activities/1",
		"actor":    "https://remote.example/users/a",
	})
	require.NoError(t, err)
	require.True(t, strings.Contains(out, "https://remote.example/activities/1"))
}
