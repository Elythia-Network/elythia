package ld

import (
	"errors"
	"fmt"
	"strings"

	"github.com/piprate/json-gold/ld"
)

// ErrUnsignedStatements is returned when a document carries statements that
// the conversion to RDF leaves out, i.e. content a signature over the
// canonical form does not cover.
var ErrUnsignedStatements = errors.New("ld-sig: document has statements the signature does not cover")

// toRDFStrict converts an expanded document to an RDF dataset like
// json-gold's JsonLdApi.ToRDF, and fails with ErrUnsignedStatements when the
// conversion leaves out any statement of the document.
//
// **署名が覆うのは RDF の triple だけ。** json-gold の RDF への変換は、triple に
// できない文 (未定義の語が AS2 の `@vocab: "_:"` で blank node になった述語、
// 相対 IRI の node やその参照、妥当でない言語タグや IRI を持つ値) を、エラーに
// せず落とす。一方で compact はそれらを残すので、落ちた文は「署名が通った文書」の
// 中に、署名されないまま残る。転送された活動では、その文書がそのまま handler へ
// 渡る。
//
// 落ちる形を1つずつ数え上げると、数え漏れがそのまま穴になる。ここでは形を
// 問わず、node map が持つ文の数と、実際にできた triple の数を比べる。1つでも
// 落ちていれば数が合わない。upstream の jsonld.js は正規化を safe mode で行い、
// 同じ文書を検証の失敗にする (blank node の述語、相対 IRI、妥当でない言語タグ)。
//
// **見ているのは、node map から RDF への変換で落ちる文だけ。** 展開が解釈して
// 消すもの (入れ子の @context、`@nest` の入れ物) と、展開した形に残っても
// triple にならない予約語 (`@index`) は数に現れない。compact 後の文書にそれらが
// 残っていないことは、CheckCompactedKeys が見る。
//
// 数が合っても拒否する形が2つある (countStatements): blank node の述語と、
// blank node の型。どちらも、名前が署名に入らない。
//
// 変換そのものは JsonLdApi.ToRDF と同じ手順で行う (node map を作り、graph ごとに
// GraphToRDF を呼ぶ)。数えるために node map が要るので、ToRDF を呼ばずに自前で
// 組み立てている。
func toRDFStrict(expanded any, opts *ld.JsonLdOptions) (*ld.RDFDataset, error) {
	issuer := ld.NewIdentifierIssuer("_:b")
	nodeMap := map[string]any{"@default": map[string]any{}}
	if _, err := ld.NewJsonLdApi().GenerateNodeMap(expanded, nodeMap, "@default", issuer, "", "", nil); err != nil {
		return nil, err
	}

	dataset := ld.NewRDFDataset()
	want := 0
	for graphName, graphVal := range nodeMap {
		graph, ok := graphVal.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: graph %q is not a node map", ErrUnsignedStatements, graphName)
		}
		n, err := countStatements(graph)
		if err != nil {
			return nil, err
		}
		want += n
		if ld.IsRelativeIri(graphName) {
			continue
		}
		dataset.GraphToRDF(graphName, graph, issuer, opts.ProduceGeneralizedRdf)
	}

	got := 0
	for _, quads := range dataset.Graphs {
		for _, q := range quads {
			// リストの中の相対 IRI は、目的語が nil の quad として残る
			// (json-gold の parseList)。数には入れない。
			if q == nil || q.Subject == nil || q.Predicate == nil || q.Object == nil {
				continue
			}
			got++
		}
	}
	if got != want {
		return nil, fmt.Errorf("%w: %d of %d statements", ErrUnsignedStatements, want-got, want)
	}
	return dataset, nil
}

// countStatements returns the number of RDF triples a graph of a node map
// stands for when nothing is left out.
func countStatements(graph map[string]any) (int, error) {
	total := 0
	for id, nodeVal := range graph {
		node, ok := nodeVal.(map[string]any)
		if !ok {
			return 0, fmt.Errorf("%w: node %q is not an object", ErrUnsignedStatements, id)
		}
		for property, value := range node {
			if property != "@type" && ld.IsKeyword(property) {
				continue
			}
			// **blank node の述語は、値が無くても拒否する。** 値が空の配列なら
			// 落ちる文は 0 個で数は合うが、述語の名前は compact でそのまま
			// 出力のキーになる (`"sensitive": []` のように、キーがあるだけで
			// handler の読みが変わるものがある)。
			if strings.HasPrefix(property, "_:") {
				return 0, fmt.Errorf("%w: predicate of node %q is not defined by the context", ErrUnsignedStatements, id)
			}
			values, ok := value.([]any)
			if !ok {
				return 0, fmt.Errorf("%w: property %q of node %q is not an array", ErrUnsignedStatements, property, id)
			}
			for _, item := range values {
				// **blank node の型は、triple にはなるが名前が署名に入らない。**
				// 正規化が blank node のラベルを付け替えるので、context で定義
				// されていない型は、別の未定義の名前に書き換えても署名の値が
				// 変わらない。handler は型の名前で処理を振り分ける。
				if t, ok := item.(string); ok && property == "@type" && strings.HasPrefix(t, "_:") {
					return 0, fmt.Errorf("%w: type of node %q is not defined by the context", ErrUnsignedStatements, id)
				}
				total += 1 + listStatements(item)
			}
		}
	}
	return total, nil
}

// listStatements returns the number of triples that spell out the list held
// by item (rdf:first and rdf:rest for every element, recursively), or 0 when
// item is not a list object.
func listStatements(item any) int {
	m, ok := item.(map[string]any)
	if !ok {
		return 0
	}
	list, ok := m["@list"].([]any)
	if !ok {
		return 0
	}
	n := 2 * len(list)
	for _, elem := range list {
		n += listStatements(elem)
	}
	return n
}

// compactedKeywords are the keys starting with `@` that a document compacted
// into InboxCompactContext carries below its top-level @context: a value
// object that cannot be reduced to a scalar and a list in a property that is
// not a list container. @id and @type come out under their aliases.
var compactedKeywords = map[string]struct{}{
	"@value":    {},
	"@language": {},
	"@list":     {},
}

// CheckCompactedKeys reports ErrUnsignedStatements when a compacted document
// carries, below its top-level @context, a key starting with `@` other than
// the ones a value or a list needs.
//
// **compact 後の文書は、検証でもう一度展開される。** そのとき入れ子の `@context`
// は解釈されて語の意味を変え、`@nest` の中身は外の node の文になり、`@index` は
// どの triple にもならない。一方で handler は、compact 後の文書のキーをそのまま
// 読む。こういうキーが残っていると、検証が見る内容と handler が読む内容が
// 食い違う。正当な文書の入れ子の `@context` は compact が解釈して消すので、
// 残らない。値や、プロパティを持つ node に付いた `@index` と、値の
// `@direction` は、生の文書がそう書いていれば残る (Misskey・Mastodon は
// 書かない)。
func CheckCompactedKeys(doc map[string]any) error {
	for k, v := range doc {
		if k == "@context" {
			continue
		}
		if err := checkCompactedKey(k); err != nil {
			return err
		}
		if err := checkCompactedValue(v); err != nil {
			return err
		}
	}
	return nil
}

func checkCompactedKey(k string) error {
	if len(k) == 0 || k[0] != '@' {
		return nil
	}
	if _, ok := compactedKeywords[k]; ok {
		return nil
	}
	return fmt.Errorf("%w: key %q in the compacted document", ErrUnsignedStatements, k)
}

func checkCompactedValue(v any) error {
	switch t := v.(type) {
	case map[string]any:
		for k, sub := range t {
			if err := checkCompactedKey(k); err != nil {
				return err
			}
			if err := checkCompactedValue(sub); err != nil {
				return err
			}
		}
	case []any:
		for _, sub := range t {
			if err := checkCompactedValue(sub); err != nil {
				return err
			}
		}
	}
	return nil
}
