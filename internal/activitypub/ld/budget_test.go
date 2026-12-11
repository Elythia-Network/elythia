package ld

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// Normalize stops when the canonicalization needs more work than the
// processor's budget, even for a document the complexity estimate lets
// through, and reports it as ErrTooComplex.
func TestNormalize_WorkBudget(t *testing.T) {
	// 互いを参照する blank node 3 個。ラベルの上限の内なので、見積もりは通る。
	nodes := make([]any, 3)
	for i := range nodes {
		refs := []any{}
		for j := range nodes {
			if j != i {
				refs = append(refs, map[string]any{"@id": fmt.Sprintf("_:n%d", j)})
			}
		}
		nodes[i] = map[string]any{"@id": fmt.Sprintf("_:n%d", i), "https://remote.example/p": refs}
	}
	doc := map[string]any{"@graph": nodes}
	require.NoError(t, CheckComplexity(doc))

	p := NewProcessor()
	want, err := p.Normalize(doc)
	require.NoError(t, err, "the default budget")
	require.NotEmpty(t, want)

	p = NewProcessor()
	p.budget = 1
	_, err = p.Normalize(doc)
	require.ErrorIs(t, err, ErrTooComplex)
}

// The default budget is the one the processor uses.
func TestNewProcessor_Budget(t *testing.T) {
	require.Equal(t, canonicalizationBudget, NewProcessor().budget)
}
