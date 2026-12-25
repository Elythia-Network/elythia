package server

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/id"
)

// The cleaning jobs make their cutoff ids with the configured id method, and
// with aidx (like the main generator) when the method is empty.
func TestCutoffIDFuncFor(t *testing.T) {
	at := time.Date(2026, 9, 1, 2, 3, 4, 0, time.UTC)
	for _, tc := range []struct{ configured, want string }{
		{"aid", "aid"},
		{"aidx", "aidx"},
		{"meid", "meid"},
		{"meidg", "meidg"},
		{"objectid", "objectid"},
		{"ulid", "ulid"},
		{"", "aidx"},
	} {
		t.Run(tc.configured, func(t *testing.T) {
			got := cutoffIDFuncFor(tc.configured)(at)
			gen, err := id.NewGenerator(tc.want)
			require.NoError(t, err)
			require.Len(t, got, len(gen.Generate(at)))
			parsed, err := gen.ParseTime(got)
			require.NoError(t, err)
			assert.WithinDuration(t, at, parsed, time.Second)
			// 同じ時刻の、その方式の ID と同じ先頭 (時刻の部分) を持つ。
			assert.Equal(t, gen.Generate(at)[:8], got[:8])
		})
	}
}

// An unknown method must not silently become aidx.
func TestNewIDGenerator_UnknownMethodPanics(t *testing.T) {
	assert.PanicsWithValue(t,
		`server: unknown id method "no-such-method" (expected one of aid, aidx, meid, meidg, ulid, objectid)`,
		func() { newIDGenerator("no-such-method") })
	assert.Panics(t, func() { cutoffIDFuncFor("no-such-method") })
}

// The cleaning jobs are handed a cutoff id function made from the configured
// id method, each its own.
//
// 普通に書いたときの退行 (aidx に固定した関数を渡す、1 つを使い回す) を拾う。
// 振る舞いは processors のテストが確かめる。
func TestQueueWiring_CleaningJobsGetTheConfiguredCutoffID(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "wiring_queue.go", nil, 0)
	require.NoError(t, err)
	// 呼び出しの名前 → 期限の ID の関数を渡す引数の位置。
	want := map[string]int{
		"NewCleanRemoteNotesProcessor":        1,
		"NewOrphanAttachmentCleanupProcessor": 3,
	}
	found := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		idx, ok := want[sel.Sel.Name]
		if !ok || idx >= len(call.Args) {
			return true
		}
		var b strings.Builder
		require.NoError(t, printer.Fprint(&b, fset, call.Args[idx]))
		found[sel.Sel.Name] = b.String()
		return true
	})
	for name := range want {
		assert.Equal(t, "cutoffIDFuncFor(s.config.ID)", found[name], name)
	}
}

// hashtags/trend is handed the cutoff id function of the configured id method.
func TestRouterWiring_TrendGetsTheConfiguredCutoffID(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "router.go", nil, 0)
	require.NoError(t, err)
	found := ""
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SetTrendCutoffID" {
			var b strings.Builder
			require.NoError(t, printer.Fprint(&b, fset, call.Args[0]))
			found = b.String()
		}
		return true
	})
	assert.Contains(t, found, "return cutoffIDFuncFor(s.config.ID)(t)")
}
