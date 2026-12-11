package ld

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

const vlBase = "https://remote.example/"

func distinctValues(n int) []any {
	v := make([]any, n)
	for i := range v {
		v[i] = map[string]any{"@value": fmt.Sprint(i)}
	}
	return v
}

func prefixedIRIs(prefix string, n int) []any {
	v := make([]any, n)
	for i := range v {
		v[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return v
}

// The values of one subject and property are bounded. 境界はリテラルで書く。
func TestCheckValueComparisons_OneProperty(t *testing.T) {
	doc := func(n int) any {
		return []any{map[string]any{"@id": vlBase + "a", vlBase + "v": distinctValues(n)}}
	}
	require.NoError(t, checkValueComparisons(doc(1024)))
	require.ErrorIs(t, checkValueComparisons(doc(1025)), ErrTooComplex)
}

// The values of the nodes with the same @id are added to one subject.
func TestCheckValueComparisons_SameID(t *testing.T) {
	occurrence := map[string]any{"@id": vlBase + "x", vlBase + "v": distinctValues(600)}
	other := map[string]any{"@id": vlBase + "y", vlBase + "v": distinctValues(600)}
	require.NoError(t, checkValueComparisons([]any{occurrence, other}), "different subjects")
	require.ErrorIs(t, checkValueComparisons([]any{occurrence, occurrence}), ErrTooComplex, "the same subject")

	// ID の無い node は、それぞれ別の主語。
	blank := map[string]any{vlBase + "v": distinctValues(600)}
	require.NoError(t, checkValueComparisons([]any{blank, blank}))

	// 空文字列の @id は 1 つの主語にまとめられる。
	empty := map[string]any{"@id": "", vlBase + "v": distinctValues(600)}
	require.ErrorIs(t, checkValueComparisons([]any{empty, empty}), ErrTooComplex)
}

// @type and reverse properties are added the same way.
func TestCheckValueComparisons_TypeAndReverse(t *testing.T) {
	types := func(n int) any {
		return []any{map[string]any{"@id": vlBase + "a", "@type": prefixedIRIs(vlBase+"T", n)}}
	}
	require.NoError(t, checkValueComparisons(types(1024)))
	require.ErrorIs(t, checkValueComparisons(types(1025)), ErrTooComplex)
	require.ErrorIs(t, checkValueComparisons([]any{map[string]any{"@id": vlBase + "a", "@type": vlBase + "T"}, map[string]any{"@id": vlBase + "a", "@type": prefixedIRIs(vlBase+"U", 1024)}}), ErrTooComplex, "a single @type adds one")

	reverse := func(n int) any {
		subjects := make([]any, n)
		for i := range subjects {
			subjects[i] = map[string]any{"@id": vlBase + "y"}
		}
		return []any{map[string]any{"@id": vlBase + "a", "@reverse": map[string]any{vlBase + "r": subjects}}}
	}
	require.NoError(t, checkValueComparisons(reverse(1024)))
	require.ErrorIs(t, checkValueComparisons(reverse(1025)), ErrTooComplex)
	// 逆向きの値は、参照される側の node に足される。別々の node から同じ node へ。
	fromMany := func(n int) any {
		nodes := make([]any, n)
		for i := range nodes {
			nodes[i] = map[string]any{"@id": fmt.Sprintf("%sa/%d", vlBase, i), "@reverse": map[string]any{vlBase + "r": []any{map[string]any{"@id": vlBase + "y"}}}}
		}
		return nodes
	}
	require.NoError(t, checkValueComparisons(fromMany(1024)))
	require.ErrorIs(t, checkValueComparisons(fromMany(1025)), ErrTooComplex)
}

// Each graph has its own subjects; @included adds to the current graph.
func TestCheckValueComparisons_Graphs(t *testing.T) {
	node := map[string]any{"@id": vlBase + "x", vlBase + "v": distinctValues(600)}
	require.NoError(t, checkValueComparisons([]any{node, map[string]any{"@id": vlBase + "g", "@graph": []any{node}}}), "different graphs")
	require.ErrorIs(t, checkValueComparisons([]any{map[string]any{"@id": vlBase + "g", "@graph": []any{node, node}}}), ErrTooComplex, "the same graph")
	require.ErrorIs(t, checkValueComparisons([]any{node, map[string]any{"@id": vlBase + "h", "@included": []any{node}}}), ErrTooComplex, "included")

	// `@default` と書いた @graph は既定のグラフ。
	require.ErrorIs(t, checkValueComparisons([]any{node, map[string]any{"@id": "@default", "@graph": []any{node}}}), ErrTooComplex, "@default")

	// グラフの最上位に直に置かれた値は、json-gold と同じく、そのグラフの 1 つの
	// 組として数える (展開した形には来ないが、来ても多めに数える側に倒れる)。
	root := func(n int) any {
		return []any{map[string]any{"@id": vlBase + "g", "@graph": distinctValues(n)}}
	}
	require.NoError(t, checkValueComparisons(root(1024)))
	require.ErrorIs(t, checkValueComparisons(root(1025)), ErrTooComplex)
	split := []any{map[string]any{"@id": vlBase + "g", "@graph": distinctValues(600)}, map[string]any{"@id": vlBase + "g", "@graph": distinctValues(600)}}
	require.ErrorIs(t, checkValueComparisons(split), ErrTooComplex, "the same graph in two places")
}

// The values in a list are not compared: the list is one value.
func TestCheckValueComparisons_Lists(t *testing.T) {
	values := append(distinctValues(1023), map[string]any{"@list": distinctValues(60)})
	require.NoError(t, checkValueComparisons([]any{map[string]any{"@id": vlBase + "a", vlBase + "v": values}}))
	// リストそのものは、親のプロパティの値 1 つとして数える。
	values = append(distinctValues(1024), map[string]any{"@list": distinctValues(1)})
	require.ErrorIs(t, checkValueComparisons([]any{map[string]any{"@id": vlBase + "a", vlBase + "v": values}}), ErrTooComplex)

	// リストの中の node の値は数える。
	inList := map[string]any{"@list": []any{map[string]any{"@id": vlBase + "x", vlBase + "v": distinctValues(1025)}}}
	require.ErrorIs(t, checkValueComparisons([]any{map[string]any{"@id": vlBase + "a", vlBase + "l": []any{inList}}}), ErrTooComplex)
}

// Normalize applies the bound, also to the signature options.
func TestNormalize_RejectsTooManyValues(t *testing.T) {
	_, err := NewProcessor().Normalize(activityWith(map[string]any{"type": "Note", "id": vlBase + "notes/1", vlBase + "ns#v": prefixedIRIs("v", 1025)}))
	require.ErrorIs(t, err, ErrTooComplex)

	sig := map[string]any{"type": "RsaSignature2017", "creator": vlBase + "users/1#main-key", "created": "2026-12-11T00:00:00.000Z",
		vlBase + "q": prefixedIRIs("v", 1025)}
	_, err = NewProcessor().SignedCreated(sig)
	require.ErrorIs(t, err, ErrTooComplex)

	_, err = NewProcessor().Normalize(activityWith(map[string]any{"type": "Note", "id": vlBase + "notes/1", vlBase + "ns#v": prefixedIRIs("v", 1000)}))
	require.NoError(t, err)
}

// A panic of json-gold on a document is an error of the processing.
func TestNormalize_JSONLDPanicIsAnError(t *testing.T) {
	// JSON から読んだ文書には現れない Go の int で、ToRDF を panic させる。
	doc := map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": vlBase + "a", "type": "Note",
		"replies": map[string]any{"type": "Collection", "totalItems": 3}}
	_, err := NewProcessor().Normalize(doc)
	require.ErrorIs(t, err, errJSONLDPanic)

	require.ErrorIs(t, recoverPanic(func() error { panic("x") }), errJSONLDPanic)
	require.NoError(t, recoverPanic(func() error { return nil }))
}
