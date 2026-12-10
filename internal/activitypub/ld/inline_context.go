package ld

import "fmt"

// maxNestedContexts bounds the number of @context entries below the top level
// of a document.
//
// 入れ子の @context は、現れるたびに解釈し直される (json-gold は解釈した
// context を使い回さない)。preload 済みの context の IRI でも、解釈の作業量は
// その定義の大きさになる。Misskey・Mastodon と Elythia は入れ子の @context を
// 送らない。CherryPick のチャットは note に 1 つ載せる。
const maxNestedContexts = 16

// checkInlineContexts limits the @context entries of doc before it is
// expanded or compacted: it rejects scoped contexts (a term definition with
// its own @context) and too many nested @context entries.
//
// **展開や compact より前に呼ぶ。** どちらも @context を解釈する処理で、
// CheckComplexity や展開した形の見積もりより前に作業量が決まる。scoped
// context は、その語が使われるたびに解釈し直される。
func checkInlineContexts(doc any) error {
	nested := 0
	return walkContexts(doc, true, &nested)
}

func walkContexts(v any, top bool, nested *int) error {
	switch t := v.(type) {
	case map[string]any:
		for k, sub := range t {
			if k == "@context" {
				if !top {
					*nested++
					if *nested > maxNestedContexts {
						return fmt.Errorf("%w: more than %d nested contexts", ErrTooComplex, maxNestedContexts)
					}
				}
				if term, ok := scopedTerm(sub); ok {
					return fmt.Errorf("%w: scoped context in the definition of %q", ErrTooComplex, term)
				}
			}
			if err := walkContexts(sub, false, nested); err != nil {
				return err
			}
		}
	case []any:
		for _, sub := range t {
			// トップレベルの配列の要素は、それぞれが文書の最上位。
			if err := walkContexts(sub, top, nested); err != nil {
				return err
			}
		}
	}
	return nil
}

// scopedTerm returns a term of the context ctx (a context object or an array
// of them) whose definition has an @context.
func scopedTerm(ctx any) (string, bool) {
	switch t := ctx.(type) {
	case map[string]any:
		for term, def := range t {
			if m, ok := def.(map[string]any); ok {
				if _, scoped := m["@context"]; scoped {
					return term, true
				}
			}
		}
	case []any:
		for _, c := range t {
			if term, ok := scopedTerm(c); ok {
				return term, true
			}
		}
	}
	return "", false
}
