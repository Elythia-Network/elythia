package charts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/core/chart"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allSchemas4335 lists every chart definition of this package by its function
// name. TestPerUserChartTablesMatchSchemas fails when a Schema* function is
// added without being listed here.
var allSchemas4335 = map[string]func() chart.Schema{
	"SchemaActiveUsers":      SchemaActiveUsers,
	"SchemaApRequest":        SchemaApRequest,
	"SchemaDrive":            SchemaDrive,
	"SchemaFederation":       SchemaFederation,
	"SchemaInstance":         SchemaInstance,
	"SchemaNotes":            SchemaNotes,
	"SchemaUsers":            SchemaUsers,
	"SchemaPerUserDrive":     SchemaPerUserDrive,
	"SchemaPerUserFollowing": SchemaPerUserFollowing,
	"SchemaPerUserNotes":     SchemaPerUserNotes,
	"SchemaPerUserPv":        SchemaPerUserPv,
	"SchemaPerUserReaction":  SchemaPerUserReaction,
}

// TestPerUserChartTablesMatchSchemas checks that the per-user chart tables the
// daily clean purges (repository.PerUserChartTables, #4335) are exactly the
// hour and day tables of the charts grouped by user, i.e. every grouped chart
// but instance (grouped by host).
func TestPerUserChartTablesMatchSchemas(t *testing.T) {
	// このパッケージのソースから Schema* の関数をすべて拾い、上の表と突き合わせる。
	// 新しいチャートを足したときに、利用者で分けたものが掃除から漏れないようにするため。
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", e.Name()), nil, 0)
		require.NoError(t, err)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Schema") {
				found[fn.Name.Name] = true
			}
		}
	}
	require.NotEmpty(t, found, "Schema* の関数を拾えていない")
	for name := range found {
		assert.Contains(t, allSchemas4335, name, "%s を allSchemas4335 に足し、利用者で分けるチャートか確かめること", name)
	}
	for name := range allSchemas4335 {
		assert.True(t, found[name], "allSchemas4335 の %s が無い", name)
	}

	var want []string
	for _, f := range allSchemas4335 {
		s := f()
		if !s.Grouped || s.Name == "instance" {
			continue
		}
		want = append(want, chart.HourTableName(s.Name), chart.DayTableName(s.Name))
	}
	require.Len(t, want, 10, "利用者で分けたチャートは 5 種のはず")
	assert.ElementsMatch(t, want, repository.PerUserChartTables)
}
