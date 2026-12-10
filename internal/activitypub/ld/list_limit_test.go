package ld

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// distinctIRIs returns n different IRIs. 値が全て違うものにしておくと、判定を
// 外す変異のときも正規化がすぐ終わる。
func distinctIRIs(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = fmt.Sprintf("https://remote.example/items/%d", i)
	}
	return out
}

func activityWith(obj map[string]any) map[string]any {
	return map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"type":     "Create",
		"id":       "https://remote.example/activities/1",
		"actor":    "https://remote.example/users/1",
		"object":   obj,
	}
}

// RDF lists hold at most maxListItems items in total. orderedItems is a list
// in the ActivityStreams context, so it is counted after expansion.
func TestNormalize_ListItemsLimit(t *testing.T) {
	_, err := NewProcessor().Normalize(activityWith(map[string]any{"type": "OrderedCollection", "orderedItems": distinctIRIs(maxListItems)}))
	require.NoError(t, err)

	_, err = NewProcessor().Normalize(activityWith(map[string]any{"type": "OrderedCollection", "orderedItems": distinctIRIs(maxListItems + 1)}))
	require.ErrorIs(t, err, ErrTooComplex)
}

// The items of all lists are added up.
func TestNormalize_ListItemsAcrossLists(t *testing.T) {
	half := maxListItems/2 + 1
	_, err := NewProcessor().Normalize(activityWith(map[string]any{"type": "Collection", "items": []any{
		map[string]any{"type": "OrderedCollection", "orderedItems": distinctIRIs(half), "name": "a"},
		map[string]any{"type": "OrderedCollection", "orderedItems": distinctIRIs(half), "name": "b"},
	}}))
	require.ErrorIs(t, err, ErrTooComplex)
}

// Whether an array is a list depends on the context: an explicit @list and a
// term defined with @container: @list count, the same array as a set does not.
func TestNormalize_ListItemsFollowTheContext(t *testing.T) {
	obj := map[string]any{"type": "Note", "https://remote.example/ns#p": map[string]any{"@list": distinctIRIs(maxListItems + 1)}}
	_, err := NewProcessor().Normalize(activityWith(obj))
	require.ErrorIs(t, err, ErrTooComplex, "an explicit @list")

	listCtx := []any{"https://www.w3.org/ns/activitystreams", map[string]any{
		"seq": map[string]any{"@id": "https://remote.example/ns#seq", "@container": "@list"},
		"bag": map[string]any{"@id": "https://remote.example/ns#bag", "@container": "@set"},
	}}
	doc := activityWith(map[string]any{"type": "Note", "seq": distinctIRIs(maxListItems + 1)})
	doc["@context"] = listCtx
	_, err = NewProcessor().Normalize(doc)
	require.ErrorIs(t, err, ErrTooComplex, "a term defined as a list in an inline context")

	doc = activityWith(map[string]any{"type": "Note", "bag": distinctIRIs(maxListItems + 1)})
	doc["@context"] = listCtx
	_, err = NewProcessor().Normalize(doc)
	require.NoError(t, err, "a set is not a list")
}

func TestCountListItems_Nested(t *testing.T) {
	expanded := []any{map[string]any{"p": []any{map[string]any{"@list": []any{
		map[string]any{"@value": "a"},
		map[string]any{"@list": []any{map[string]any{"@value": "b"}, map[string]any{"@value": "c"}}},
	}}}}}
	require.Equal(t, 4, countListItems(expanded))
}
