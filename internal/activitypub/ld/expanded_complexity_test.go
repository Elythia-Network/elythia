package ld

import (
	"fmt"
	"testing"

	ldlib "github.com/piprate/json-gold/ld"
	"github.com/stretchr/testify/require"
)

// Identifiers that become blank node labels only after expansion (a prefix
// defined as `_:` in a nested @context) are counted as labels. Without the
// expanded check they look like IRIs to CheckComplexity.
func TestNormalize_LabelsCountedAfterExpansion(t *testing.T) {
	n := maxBlankNodeLabels + 1
	nodes := make([]any, n)
	for i := range nodes {
		nodes[i] = map[string]any{"@id": fmt.Sprintf("x:n%d", i), "https://remote.example/p": fmt.Sprintf("v%d", i)}
	}
	sig := map[string]any{
		"type":    "RsaSignature2017",
		"creator": "https://remote.example/users/1#main-key",
		"created": "2026-12-11T00:00:00.000Z",
		"https://remote.example/q": map[string]any{
			"@context":                 map[string]any{"x": "_:"},
			"https://remote.example/p": nodes,
		},
	}
	require.NoError(t, CheckComplexity(signedOptions(sig)), "the JSON form does not show the labels")
	_, err := NewProcessor().SignedCreated(sig)
	require.ErrorIs(t, err, ErrTooComplex)

	// 同じ形で、ラベルが上限の内なら通る。
	sig["https://remote.example/q"].(map[string]any)["https://remote.example/p"] = nodes[:maxBlankNodeLabels-1]
	_, err = NewProcessor().SignedCreated(sig)
	require.NoError(t, err)
}

// Value objects (@value) of the expanded form are not nodes: many identical
// literal values pass.
func TestNormalize_ValueObjectsAreNotNodes(t *testing.T) {
	values := make([]any, 3*maxIdenticalBlankNodes)
	for i := range values {
		values[i] = "same"
	}
	_, err := NewProcessor().Normalize(activityWith(map[string]any{"type": "Note", "id": "https://remote.example/notes/1", "https://remote.example/ns#v": values}))
	require.NoError(t, err)
}

// Identical blank nodes and the total of blank nodes are also counted after
// expansion.
func TestCheckExpandedComplexity_Limits(t *testing.T) {
	same := make([]any, maxIdenticalBlankNodes+1)
	for i := range same {
		same[i] = map[string]any{"https://remote.example/p": []any{map[string]any{"@value": "x"}}}
	}
	require.ErrorIs(t, checkExpandedComplexity([]any{map[string]any{"@id": "https://remote.example/a", "https://remote.example/q": same}}), ErrTooComplex)
	require.NoError(t, checkExpandedComplexity([]any{map[string]any{"@id": "https://remote.example/a", "https://remote.example/q": same[:maxIdenticalBlankNodes]}}))

	many := make([]any, maxBlankNodes+1)
	for i := range many {
		many[i] = map[string]any{"https://remote.example/p": []any{map[string]any{"@value": fmt.Sprintf("v%d", i)}}}
	}
	require.ErrorIs(t, checkExpandedComplexity([]any{map[string]any{"@id": "https://remote.example/a", "https://remote.example/q": many}}), ErrTooComplex)

	// IRI を持つ node は数えない。_: で始まるものは blank node。
	iris := make([]any, maxBlankNodes+1)
	for i := range iris {
		iris[i] = map[string]any{"@id": fmt.Sprintf("https://remote.example/n/%d", i)}
	}
	require.NoError(t, checkExpandedComplexity([]any{map[string]any{"@id": "https://remote.example/a", "https://remote.example/q": iris}}))
	labels := []any{}
	for i := 0; i <= maxBlankNodeLabels; i++ {
		labels = append(labels, map[string]any{"@id": fmt.Sprintf("_:b%d", i)})
	}
	require.ErrorIs(t, checkExpandedComplexity(labels), ErrTooComplex)
	require.ErrorIs(t, checkExpandedComplexity([]any{map[string]any{"@id": "https://remote.example/a", "@type": []any{"_:t0", "_:t1", "_:t2", "_:t3", "_:t4"}}}), ErrTooComplex, "labels in @type")
}

// The contents of a @json literal are not nodes.
func TestCheckExpandedComplexity_JSONLiteral(t *testing.T) {
	same := make([]any, 3*maxIdenticalBlankNodes)
	for i := range same {
		same[i] = map[string]any{"k": "v", "@id": fmt.Sprintf("_:j%d", i)}
	}
	doc := []any{map[string]any{"@id": "https://remote.example/a", "https://remote.example/blob": []any{map[string]any{"@type": "@json", "@value": same}}}}
	require.NoError(t, checkExpandedComplexity(doc))

	// 型だけが違う値を持つ node は、別の形として数える。
	typed := make([]any, maxIdenticalBlankNodes+1)
	for i := range typed {
		typed[i] = map[string]any{"https://remote.example/p": []any{map[string]any{"@value": "1", "@type": fmt.Sprintf("https://remote.example/t%d", i)}}}
	}
	require.NoError(t, checkExpandedComplexity([]any{map[string]any{"@id": "https://remote.example/a", "https://remote.example/q": typed}}))
}

// Scoped contexts and too many nested contexts are rejected before the
// document is normalized, as in the signature options.
func TestNormalize_RejectsInlineContexts(t *testing.T) {
	scoped := map[string]any{"wrap": map[string]any{"@id": "https://remote.example/ns#wrap", "@context": map[string]any{"a": "https://remote.example/a"}}}
	sig := map[string]any{"type": "RsaSignature2017", "creator": "https://remote.example/users/1#main-key", "created": "2026-12-11T00:00:00.000Z",
		"https://remote.example/q": map[string]any{"@context": scoped, "wrap": map[string]any{"a": "x"}}}
	_, err := NewProcessor().SignedCreated(sig)
	require.ErrorIs(t, err, ErrTooComplex, "scoped")

	nodes := make([]any, maxNestedContexts+1)
	for i := range nodes {
		nodes[i] = map[string]any{"@context": "https://w3id.org/identity/v1", "@id": fmt.Sprintf("https://remote.example/n/%d", i)}
	}
	sig = map[string]any{"type": "RsaSignature2017", "creator": "https://remote.example/users/1#main-key", "created": "2026-12-11T00:00:00.000Z",
		"https://remote.example/q": nodes}
	_, err = NewProcessor().SignedCreated(sig)
	require.ErrorIs(t, err, ErrTooComplex, "nested")
	sig["https://remote.example/q"] = nodes[:maxNestedContexts]
	_, err = NewProcessor().SignedCreated(sig)
	require.NoError(t, err, "nested within the limit")
}

// Too many nested contexts are rejected before compaction. The top-level
// @context (also of each element of a top-level array) is not counted.
func TestCompact_NestedContextsLimit(t *testing.T) {
	build := func(n int) map[string]any {
		items := make([]any, n)
		for i := range items {
			items[i] = map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "type": "Document", "url": fmt.Sprintf("https://remote.example/%d.png", i)}
		}
		return activityWith(map[string]any{"type": "Note", "id": "https://remote.example/notes/1", "attachment": items})
	}
	_, err := NewProcessor().Compact(build(maxNestedContexts+1), InboxCompactContext())
	require.ErrorIs(t, err, ErrTooComplex)
	_, err = NewProcessor().Compact(build(maxNestedContexts-1), InboxCompactContext())
	require.NoError(t, err)

	tops := make([]any, maxNestedContexts+1)
	for i := range tops {
		tops[i] = map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": fmt.Sprintf("https://remote.example/n/%d", i), "type": "Note"}
	}
	require.NoError(t, checkInlineContexts(tops))
}

// Scoped contexts (a term definition with its own @context) are rejected
// before compaction, wherever the inline context is.
func TestCompact_RejectsScopedContexts(t *testing.T) {
	scoped := map[string]any{"wrap": map[string]any{"@id": "https://remote.example/ns#wrap", "@context": map[string]any{"a": "https://remote.example/a"}}}
	for _, tc := range []struct {
		name string
		doc  map[string]any
	}{
		{"top level", map[string]any{"@context": []any{"https://www.w3.org/ns/activitystreams", scoped}, "type": "Note"}},
		{"nested", activityWith(map[string]any{"type": "Note", "@context": scoped})},
		{"type-scoped", map[string]any{"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{
			"Thing": map[string]any{"@id": "https://remote.example/ns#Thing", "@context": map[string]any{"a": "https://remote.example/a"}},
		}}, "type": "Thing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewProcessor().Compact(tc.doc, InboxCompactContext())
			require.ErrorIs(t, err, ErrTooComplex)
		})
	}

	plain := map[string]any{"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{
		"focalPoint": map[string]any{"@id": "http://joinmastodon.org/ns#focalPoint", "@container": "@list"},
	}}, "type": "Note", "id": "https://remote.example/notes/1"}
	_, err := NewProcessor().Compact(plain, InboxCompactContext())
	require.NoError(t, err, "an ordinary inline context")
}

// Normalizing the expanded form gives the same n-quads as normalizing the
// document itself, as before the expanded check.
func TestNormalize_SameAsUnexpanded(t *testing.T) {
	docs := []map[string]any{
		{"@context": "https://www.w3.org/ns/activitystreams", "type": "Note", "id": "https://remote.example/notes/1", "content": "hello", "to": []any{"https://www.w3.org/ns/activitystreams#Public"}},
		{"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{
			"toot": "http://joinmastodon.org/ns#", "focalPoint": map[string]any{"@id": "toot:focalPoint", "@container": "@list"},
		}}, "type": "Note", "id": "https://remote.example/notes/2", "contentMap": map[string]any{"ja": "こんにちは", "en": "hi"},
			"attachment": []any{map[string]any{"type": "Document", "url": "https://remote.example/a.png", "focalPoint": []any{0.5, -0.25}}}},
		{"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{
			"blob": map[string]any{"@id": "https://remote.example/ns#blob", "@type": "@json"},
		}}, "type": "Note", "id": "https://remote.example/notes/3", "blob": map[string]any{"k": []any{1, "x"}}},
	}
	for i, doc := range docs {
		p := NewProcessor()
		got, err := p.Normalize(doc)
		require.NoError(t, err, "doc %d", i)
		opts := ldlib.NewJsonLdOptions("")
		opts.DocumentLoader = NewProcessor()
		opts.Algorithm = ldlib.AlgorithmURDNA2015
		opts.Format = "application/n-quads"
		want, err := ldlib.NewJsonLdProcessor().Normalize(doc, opts)
		require.NoError(t, err, "doc %d", i)
		require.Equal(t, want, got, "doc %d", i)
		require.NotEmpty(t, got, "doc %d", i)
	}
}
