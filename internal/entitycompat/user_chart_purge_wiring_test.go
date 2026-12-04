package entitycompat

import (
	"go/ast"
	"go/parser"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDeletedUserChartPurgerIsWired checks that internal/server hands the
// daily clean job the purger of deleted users' per-user chart rows (#4335).
//
// setter で渡すので、呼び出しが消えても組み立ては通り、ジョブは何もしないまま
// 成功する。消した利用者のチャートの行が残り続けても、誰も気付けない。
func TestDeletedUserChartPurgerIsWired(t *testing.T) {
	_, files := parseServerFiles(t, parser.ParseComments)

	var args []ast.Expr
	inspectServerFiles(files, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SetDeletedUserChartPurger" && len(call.Args) == 1 {
			args = append(args, call.Args[0])
		}
		return true
	})

	require.Len(t, args, 1, "SetDeletedUserChartPurger の呼び出しが 1 つでない")
	call, ok := args[0].(*ast.CallExpr)
	require.True(t, ok, "SetDeletedUserChartPurger に構築の式以外を渡している (nil を渡せる形にしない)")
	sel, ok := call.Fun.(*ast.SelectorExpr)
	require.True(t, ok && sel.Sel.Name == "NewDeletedUserChartPurger",
		"SetDeletedUserChartPurger に repository.NewDeletedUserChartPurger(...) 以外を渡している")
}
