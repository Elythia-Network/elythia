package ld

import (
	"fmt"
	"strings"
)

// maxListItems bounds the total number of items of the RDF lists (`@list`) a
// document may hold.
//
// リストの要素は、正規化では rdf:first / rdf:rest の blank node の鎖になるが、
// どの配列がリストかは @context で決まるので、JSON の形を見る CheckComplexity
// では数えられない。展開した形 (@list が明示される) で数える。転送で届く
// activity は、普通はリストを持たない。
const maxListItems = 64

// checkExpandedComplexity applies the limits of CheckComplexity to the
// expanded form of a document, and limits the items of its RDF lists.
//
// **展開した形でも数える。** 展開する前の形では、ノードの識別子や語の意味が
// @context (入れ子のものを含む) で書き換えられるので、IRI に見える識別子が
// 展開すると blank node になることがある。展開した形では、識別子はすべて絶対の
// 形で現れるので、書き換えが効かない。
//
// 値のオブジェクト (@value) と、リストや集合の包み (@list / @set) は node では
// ないので数えない。
func checkExpandedComplexity(expanded any) error {
	c := &complexityCounter{labels: make(map[string]struct{})}
	c.walkExpanded(expanded)
	if len(c.labels) > maxBlankNodeLabels {
		return fmt.Errorf("%w: %d blank node labels after expansion (limit %d)",
			ErrTooComplex, len(c.labels), maxBlankNodeLabels)
	}
	if c.total > maxBlankNodes {
		return fmt.Errorf("%w: %d blank nodes after expansion (limit %d)", ErrTooComplex, c.total, maxBlankNodes)
	}
	if n := countListItems(expanded); n > maxListItems {
		return fmt.Errorf("%w: %d list items (limit %d)", ErrTooComplex, n, maxListItems)
	}
	return checkValueComparisons(expanded)
}

// walkExpanded counts the blank nodes and the blank node labels of the
// expanded subtree v.
func (c *complexityCounter) walkExpanded(v any) {
	switch t := v.(type) {
	case map[string]any:
		if isJSONLiteral(t) {
			// @json の値は JSON のまま 1 つのリテラルになり、中身は node ではない。
			return
		}
		for k, sub := range t {
			if k == "@id" || k == "@type" {
				c.recordLabels(sub)
				continue
			}
			c.walkExpanded(sub)
		}
		if isExpandedNode(t) {
			if id, _ := t["@id"].(string); id == "" || strings.HasPrefix(id, "_:") {
				c.total++
			}
		}
	case []any:
		for _, e := range t {
			c.walkExpanded(e)
		}
	}
}

// recordLabels records the blank node labels among the values of an @id or
// @type entry. A label is anything that starts with `_:` here (展開した形の
// 識別子なので、文法で絞らず緩い方に倒す)。
func (c *complexityCounter) recordLabels(v any) {
	var ids []string
	switch t := v.(type) {
	case string:
		ids = []string{t}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				ids = append(ids, s)
			}
		}
	}
	for _, id := range ids {
		if strings.HasPrefix(id, "_:") {
			c.labels[id] = struct{}{}
		}
	}
}

// isExpandedNode reports whether m, an object of an expanded document, is a
// node (not a value object or a list / set wrapper).
func isExpandedNode(m map[string]any) bool {
	for _, k := range []string{"@value", "@list", "@set"} {
		if _, ok := m[k]; ok {
			return false
		}
	}
	return true
}

// isJSONLiteral reports whether m is a value object of type @json.
func isJSONLiteral(m map[string]any) bool {
	_, hasValue := m["@value"]
	typ, _ := m["@type"].(string)
	return hasValue && typ == "@json"
}

func countListItems(v any) int {
	n := 0
	switch t := v.(type) {
	case map[string]any:
		if list, ok := t["@list"].([]any); ok {
			n += len(list)
		}
		for _, sub := range t {
			n += countListItems(sub)
		}
	case []any:
		for _, sub := range t {
			n += countListItems(sub)
		}
	}
	return n
}
