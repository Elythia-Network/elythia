package entitycompat

import (
	"go/ast"
	"go/parser"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSignatureCapabilityDeclarerIsBuffered checks that the resolver records
// Ed25519 declarations through the capability buffer, not straight into the
// repository (#4334).
//
// 直接 repository を渡すと、actor を取り直すたびに同じホストの行へ時刻だけを
// 書き直す形に戻る。型はどちらも interface を満たすので、コンパイルでは気付けない。
func TestSignatureCapabilityDeclarerIsBuffered(t *testing.T) {
	_, files := parseServerFiles(t, parser.ParseComments)

	buffers := map[string]bool{}
	var args []ast.Expr
	inspectServerFiles(files, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range n.Rhs {
				call, ok := rhs.(*ast.CallExpr)
				if !ok || i >= len(n.Lhs) {
					continue
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewCapabilityBuffer" {
					if id, ok := n.Lhs[i].(*ast.Ident); ok {
						buffers[id.Name] = true
					}
				}
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SetSignatureCapabilityDeclarer" && len(n.Args) == 1 {
				args = append(args, n.Args[0])
			}
		}
		return true
	})

	require.NotEmpty(t, buffers, "internal/server に NewCapabilityBuffer の代入が見つからない (rename した?)")
	require.Len(t, args, 1, "SetSignatureCapabilityDeclarer の呼び出しが 1 つでない")
	id, ok := args[0].(*ast.Ident)
	require.True(t, ok, "SetSignatureCapabilityDeclarer に変数以外を渡している")
	assert.True(t, buffers[id.Name], "SetSignatureCapabilityDeclarer に %s を渡している。NewCapabilityBuffer で作った buffer を渡すこと", id.Name)
}
