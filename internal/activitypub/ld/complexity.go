package ld

import (
	"errors"
	"fmt"
	"strings"
)

// ErrTooComplex is returned when a document would make URDNA2015
// canonicalization take an unbounded amount of CPU time.
var ErrTooComplex = errors.New("jsonld: document too complex to canonicalize")

const (
	// maxBlankNodeLabels bounds how many DISTINCT explicit blank node labels
	// (`_:xxx`) a document may carry.
	//
	// 明示ラベル (`{"@id":"_:b0"}`) を使うと、blank node 同士が互いを参照する
	// 形 (clique) を小さな文書で作れる。URDNA2015 の作業量はその大きさで階乗に
	// 伸びる (実測: n 個の clique で n=4 1.6ms / n=7 708ms / n=9 1m52s)。
	// 正規化そのものにも作業量の上限 (urdna2015.Canonicalize) があるが、
	// ラベルはここで安く弾く。
	//
	// **Misskey も Mastodon も明示ラベルを出さない** (本家の renderer に `_:` は
	// 1 件も無い) ので、正当な activity がここに掛かることはまず無い。ノート
	// 本文にたまたま `_:x` の形が現れる可能性は残るが、4 個までは通る。
	maxBlankNodeLabels = 4

	// maxBlankNodes bounds the total number of blank nodes.
	//
	// 保険。upstream の受け入れ上限 (添付 16 / 絵文字タグ 128 /
	// プロフィール欄 16) の合計に余裕を持たせた値。
	//
	// **見積もりは下振れしうる。** `@id` / `id` を持つノードは blank node に
	// ならないものとして数えないが、`id` が `@id` へ写像されるかは
	// **document 側の `@context` 次第**。受信の LD-Signature 経路は
	// ld.InboxCompactContext へ compact した文書を normalize するので `id` は
	// AS2 の alias で `@id` になるが、compact を経ない呼び出しでは攻撃者が
	// そこを決められる。だからこの上限を単独の防御とみなさないこと (作業量そのものは
	// 正規化の上限 urdna2015.Canonicalize が抑え、展開した形でも数える)。
	maxBlankNodes = 512

	// maxComplexityDepth bounds how deep the estimator walks.
	//
	// JSON 自体に循環は無いので、これは病的に深い入力に対する保険。
	// **超えたら拒否する (fail-closed)。** 打ち切って「見なかったことにする」と、
	// payload を 33 段包むだけで**他の上限がまとめて無効になる** (実測: blank
	// node 1000 個を 40 段包むと素通りした)。
	maxComplexityDepth = 32
)

// CheckComplexity reports whether doc is small enough to canonicalize.
//
// 正規化の**前**に呼ぶこと。判定は入力の JSON 構造に対する近似で、正規化の
// 作業量そのものは urdna2015.Canonicalize の上限が抑える。ここで数えるのは、
// blank node の総数、明示ラベルの数、入れ子の深さ。
//
// **同じ形の blank node の数は数えない** (#4401)。以前は 8 個を超えると拒否して
// いたが、近似なので、選択肢ごとに同じ形の票数を持つ投票 (9 択以上) のような
// 正当な文書を拒否していた。作業量は正規化の上限が直接数える。
func CheckComplexity(doc any) error {
	c := &complexityCounter{labels: make(map[string]struct{})}
	if err := c.walk(doc, 0); err != nil {
		return err
	}
	if len(c.labels) > maxBlankNodeLabels {
		return fmt.Errorf("%w: %d explicit blank node labels (limit %d)",
			ErrTooComplex, len(c.labels), maxBlankNodeLabels)
	}
	if c.total > maxBlankNodes {
		return fmt.Errorf("%w: %d blank nodes (limit %d)", ErrTooComplex, c.total, maxBlankNodes)
	}
	return nil
}

type complexityCounter struct {
	total int
	// labels は明示的な blank node 識別子 (`_:xxx`) の集合。**位置を問わず
	// 集める** — `@id` の値だけを見る形は、`@context` で `"@type": "@id"` を
	// 宣言した述語の値 (`{"claim": "_:b0"}`) で迂回できる。upstream の
	// context 自身がその宣言を 40 個以上持っている。
	labels map[string]struct{}
}

// walk counts the blank nodes and the blank node labels of the subtree
// rooted at v.
//
// `@id` を持つオブジェクトは blank node にならないので数えない。
func (c *complexityCounter) walk(v any, depth int) error {
	if depth > maxComplexityDepth {
		return fmt.Errorf("%w: nesting deeper than %d", ErrTooComplex, maxComplexityDepth)
	}
	switch t := v.(type) {
	case map[string]any:
		for _, sub := range t {
			if err := c.walk(sub, depth+1); err != nil {
				return err
			}
		}
		if !hasIRIIdentity(t) {
			c.total++
		}
	case []any:
		for _, e := range t {
			if err := c.walk(e, depth+1); err != nil {
				return err
			}
		}
	case string:
		if isBlankNodeLabel(t) {
			c.labels[t] = struct{}{}
		}
	}
	return nil
}

// isBlankNodeLabel reports whether s is an explicit JSON-LD blank node
// identifier (`_:` followed by a name).
//
// 文法は N-Triples の BLANK_NODE_LABEL に合わせて緩めに取る (先頭は英数字か
// `_`、以降は英数字 / `_` / `-` / `.`)。**緩い方に倒す** — 拾いすぎても
// 「ラベルが 4 個を超えたら拒否」に掛かるだけで、取りこぼすと迂回される。
func isBlankNodeLabel(s string) bool {
	rest, ok := strings.CutPrefix(s, "_:")
	if !ok || rest == "" {
		return false
	}
	for i, r := range rest {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		case (r == '-' || r == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}

// hasIRIIdentity reports whether the node carries an explicit identifier, in
// which case URDNA2015 labels it with that IRI instead of a blank node.
//
// **`_:` で始まるものは IRI ではない** — あれは blank node 識別子なので、
// 持っていても blank node のまま。identity とみなすと、clique の各ノードが
// まるごとカウントから外れる (この検査が最初に見落とした形)。
func hasIRIIdentity(m map[string]any) bool {
	for _, k := range []string{"@id", "id"} {
		if s, ok := m[k].(string); ok && s != "" && !isBlankNodeLabel(s) {
			return true
		}
	}
	return false
}
