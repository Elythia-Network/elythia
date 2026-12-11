package ld

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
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
	c := &complexityCounter{groups: make(map[string]int), labels: make(map[string]struct{})}
	c.walkExpanded(expanded)
	if len(c.labels) > maxBlankNodeLabels {
		return fmt.Errorf("%w: %d blank node labels after expansion (limit %d)",
			ErrTooComplex, len(c.labels), maxBlankNodeLabels)
	}
	if c.total > maxBlankNodes {
		return fmt.Errorf("%w: %d blank nodes after expansion (limit %d)", ErrTooComplex, c.total, maxBlankNodes)
	}
	for key, n := range c.groups {
		if n > maxIdenticalBlankNodes {
			return fmt.Errorf("%w: %d identical blank nodes after expansion (limit %d, shape %s)",
				ErrTooComplex, n, maxIdenticalBlankNodes, key)
		}
	}
	if n := countListItems(expanded); n > maxListItems {
		return fmt.Errorf("%w: %d list items (limit %d)", ErrTooComplex, n, maxListItems)
	}
	return checkValueComparisons(expanded)
}

// walkExpanded returns a stable digest of the expanded subtree v, counting
// its blank nodes and blank node labels.
func (c *complexityCounter) walkExpanded(v any) string {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		h := sha256.New()
		if isJSONLiteral(t) {
			// @json の値は JSON のまま 1 つのリテラルになり、中身は node ではない。
			return fmt.Sprintf("json:%v", t["@value"])
		}
		for _, k := range keys {
			var sub string
			if k == "@id" || k == "@type" {
				sub = c.identifierDigest(t[k])
			} else {
				sub = c.walkExpanded(t[k])
			}
			h.Write([]byte(k))
			h.Write([]byte{0})
			h.Write([]byte(sub))
			h.Write([]byte{0})
		}
		digest := hex.EncodeToString(h.Sum(nil)[:8])
		if isExpandedNode(t) {
			if id, _ := t["@id"].(string); id == "" || strings.HasPrefix(id, "_:") {
				c.total++
				c.groups[digest]++
			}
		}
		return digest
	case []any:
		h := sha256.New()
		for _, e := range t {
			h.Write([]byte(c.walkExpanded(e)))
			h.Write([]byte{0})
		}
		return hex.EncodeToString(h.Sum(nil)[:8])
	default:
		// 値は @value の中にしか現れず、node にはならない。形の比較には使う。
		return fmt.Sprintf("v:%v", t)
	}
}

// identifierDigest records the blank node labels among the values of an @id
// or @type entry and returns their digest. A label is anything that starts
// with `_:` here (展開した形の識別子なので、文法で絞らず緩い方に倒す)。
func (c *complexityCounter) identifierDigest(v any) string {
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
	parts := make([]string, len(ids))
	for i, id := range ids {
		if strings.HasPrefix(id, "_:") {
			c.labels[id] = struct{}{}
			// ラベルは正規化で付け直されるので、形の比較では区別しない。
			parts[i] = "_:"
			continue
		}
		parts[i] = id
	}
	return "i:" + strings.Join(parts, "\x00")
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
