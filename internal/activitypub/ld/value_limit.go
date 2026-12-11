package ld

import (
	"fmt"
	"strconv"
)

// maxValueComparisons bounds the comparisons json-gold makes while it turns
// an expanded document into RDF.
//
// json-gold の ToRDF は node map を作るとき、(グラフ, 主語, プロパティ) ごとに、
// 値を 1 つ足すたびにその組の既存の値と重複を比べる (ld.AddValue)。比較の回数は
// 組ごとの値の数の 2 乗で伸び、正規化の作業量の上限 (urdna2015.Canonicalize)
// より前に走る。1 つのプロパティに 1024 個の値を置ける大きさにしてある。
const maxValueComparisons = 1 << 20

// checkValueComparisons reports an error when turning the expanded document
// into RDF would compare more values than maxValueComparisons.
//
// json-gold の GenerateNodeMap と同じ順に展開した形をたどり、値を足す組ごとに
// 値の数を数える。同じ @id の node は、何度現れても 1 つの主語にまとめられる。
// @list の中の値は比べずに足されるので数えない。
func checkValueComparisons(expanded any) error {
	c := &valueCounter{counts: make(map[valueKey]int)}
	c.walk(expanded, "@default", "", "", false, false)
	total := 0
	for _, n := range c.counts {
		total += n * n
		if total > maxValueComparisons {
			return fmt.Errorf("%w: too many values to compare while converting to RDF", ErrTooComplex)
		}
	}
	return nil
}

type valueKey struct {
	graph, subject, property string
}

type valueCounter struct {
	counts map[valueKey]int
	fresh  int
}

// walk follows GenerateNodeMap: element is added as a value of (graph,
// subject, property) unless it is in a list. reverse means element is the
// subject of a reverse property, so the value is added to element itself.
func (c *valueCounter) walk(element any, graph, subject, property string, inList, reverse bool) {
	switch t := element.(type) {
	case []any:
		for _, item := range t {
			c.walk(item, graph, subject, property, inList, reverse)
		}
	case map[string]any:
		if _, ok := t["@value"]; ok {
			c.add(graph, subject, property, inList, 1)
			return
		}
		if items, ok := t["@list"]; ok {
			c.add(graph, subject, property, inList, 1)
			c.walk(items, graph, subject, property, true, false)
			return
		}
		// **@id が無いことはキーの有無で見る。** 空文字列の @id は、json-gold では
		// 1 つの主語にまとめられる (ID の無い node だけが、それぞれ別の主語になる)。
		// グラフの名前には @id をそのまま使う (`@default` と書いた @graph は既定の
		// グラフに足される)。主語の名前には接頭辞を付けて、ID の無い node と分ける。
		var id, graphName string
		if v, ok := t["@id"]; ok {
			graphName, _ = v.(string)
			id = "@id:" + graphName
		} else {
			c.fresh++
			id = "\x00" + strconv.Itoa(c.fresh)
			graphName = id
		}
		if reverse {
			c.add(graph, id, property, false, 1)
		} else if property != "" {
			c.add(graph, subject, property, inList, 1)
		}
		if types, ok := t["@type"].([]any); ok {
			c.add(graph, id, "@type", false, len(types))
		} else if _, ok := t["@type"].(string); ok {
			c.add(graph, id, "@type", false, 1)
		}
		if rev, ok := t["@reverse"].(map[string]any); ok {
			for p, vs := range rev {
				c.walk(vs, graph, id, p, false, true)
			}
		}
		if g, ok := t["@graph"]; ok {
			c.walk(g, graphName, "", "", false, false)
		}
		if inc, ok := t["@included"]; ok {
			c.walk(inc, graph, "", "", false, false)
		}
		for p, v := range t {
			switch p {
			case "@id", "@type", "@index", "@reverse", "@graph", "@included":
				continue
			}
			c.walk(v, graph, id, p, false, false)
		}
	}
}

// add counts n values added to (graph, subject, property). subject "" is the
// top of a graph, of @included or of the document (そこに直に置かれた値は展開で
// 落ちるので実際には来ないが、来ても多めに数える側に倒れる)。
func (c *valueCounter) add(graph, subject, property string, inList bool, n int) {
	if inList {
		return
	}
	c.counts[valueKey{graph, subject, property}] += n
}
