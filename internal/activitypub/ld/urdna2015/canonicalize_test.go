package urdna2015

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/piprate/json-gold/ld"
	"github.com/stretchr/testify/require"
)

// normalizationVectors returns the paths of the URDNA2015 test vectors that
// json-gold ships (W3C RDF Dataset Canonicalization test suite), without
// test060 which json-gold also skips.
func normalizationVectors(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/piprate/json-gold")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	require.NoError(t, err, "locate json-gold")
	dir := filepath.Join(strings.TrimSpace(string(out)), "ld", "testdata", "normalization")
	paths, err := filepath.Glob(filepath.Join(dir, "test*-urdna2015.nq"))
	require.NoError(t, err)
	var vectors []string
	for _, p := range paths {
		if strings.HasSuffix(p, "test060-urdna2015.nq") {
			continue
		}
		vectors = append(vectors, p)
	}
	// 見つからなかったら落とす (空振りで緑にしない)。
	require.GreaterOrEqual(t, len(vectors), 60, "test vectors in %s", dir)
	return vectors
}

func parseInput(t *testing.T, expectedPath string) *ld.RDFDataset {
	t.Helper()
	in, err := os.ReadFile(strings.TrimSuffix(expectedPath, "-urdna2015.nq") + "-in.nq")
	require.NoError(t, err)
	ds, err := ld.ParseNQuads(string(in))
	require.NoError(t, err)
	return ds
}

// The canonical form matches the expected output of every test vector and
// the output of json-gold's own implementation.
func TestCanonicalize_TestVectors(t *testing.T) {
	for _, path := range normalizationVectors(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			got, err := Canonicalize(parseInput(t, path), math.MaxInt)
			require.NoError(t, err)
			require.Equal(t, string(want), got)

			opts := ld.NewJsonLdOptions("")
			opts.Algorithm = ld.AlgorithmURDNA2015
			opts.Format = "application/n-quads"
			gold, err := ld.NewJsonLdApi().Normalize(parseInput(t, path), opts)
			require.NoError(t, err)
			require.Equal(t, gold, got)
		})
	}
}

// usage returns the units of work the canonicalization of ds takes.
func usage(t *testing.T, ds *ld.RDFDataset) int {
	t.Helper()
	na := &normalizer{blankNodeInfo: make(map[string]*blankNodeInfo), canonicalIssuer: newIssuer("_:c14n"), budget: math.MaxInt}
	require.NoError(t, na.normalize(ds))
	return math.MaxInt - na.budget
}

// The canonicalization succeeds with exactly the budget it needs and stops
// with one unit less, on every test vector that needs any.
func TestCanonicalize_Budget(t *testing.T) {
	checked := 0
	for _, path := range normalizationVectors(t) {
		need := usage(t, parseInput(t, path))
		if need == 0 {
			continue
		}
		checked++
		_, err := Canonicalize(parseInput(t, path), need)
		require.NoError(t, err, path)
		_, err = Canonicalize(parseInput(t, path), need-1)
		require.True(t, errors.Is(err, ErrBudgetExceeded), "%s: %v", path, err)
	}
	require.Positive(t, checked)
}

// A dataset without blank nodes takes no work.
func TestCanonicalize_NoBlankNodes(t *testing.T) {
	ds, err := ld.ParseNQuads("<https://remote.example/a> <https://remote.example/p> \"x\" .\n")
	require.NoError(t, err)
	got, err := Canonicalize(ds, 0)
	require.NoError(t, err)
	require.Equal(t, "<https://remote.example/a> <https://remote.example/p> \"x\" .\n", got)
}

// cliqueNQuads returns n blank nodes that all refer to each other.
func cliqueNQuads(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if i != j {
				b.WriteString("_:n" + string(rune('0'+i)) + " <https://remote.example/p> _:n" + string(rune('0'+j)) + " .\n")
			}
		}
	}
	return b.String()
}

// The work is counted for each run of Hash N-Degree Quads and each
// permutation it examines.
func TestCanonicalize_Usage(t *testing.T) {
	for _, tc := range []struct {
		n, units int
	}{{2, 12}, {3, 75}, {4, 556}} {
		ds, err := ld.ParseNQuads(cliqueNQuads(tc.n))
		require.NoError(t, err)
		require.Equal(t, tc.units, usage(t, ds), "clique %d", tc.n)
	}
}

// randomNQuads returns a dataset of a few blank nodes, IRIs and literals in
// the default, IRI-named and blank-named graphs.
//
// ラベルは `_:c14n` で始めない。その形の入力では json-gold 自身の出力が実行ごとに
// 変わる (map の走査順に依る)。Normalize が渡す dataset は ToRDF がラベルを
// `_:b` で付け直すので、その形は来ない。
func randomNQuads(r *rand.Rand) string {
	blanks := 2 + r.IntN(5)
	node := func() string {
		if r.IntN(4) == 0 {
			return fmt.Sprintf("<https://remote.example/n%d>", r.IntN(3))
		}
		return fmt.Sprintf("_:b%d", r.IntN(blanks))
	}
	literals := []string{`"x"`, `"tab\there"`, `"line\nbreak"`, `"quote\"d"`, `"back\\slash"`, `"cr\rx"`, `"1"^^<http://www.w3.org/2001/XMLSchema#integer>`, `"hi"@en`}
	graphs := []string{"", "", " <https://remote.example/g>", " _:g0", " _:g1"}
	var b strings.Builder
	for i, quads := 0, 3+r.IntN(10); i < quads; i++ {
		obj := node()
		if r.IntN(3) == 0 {
			obj = literals[r.IntN(len(literals))]
		}
		fmt.Fprintf(&b, "%s <https://remote.example/p%d> %s%s .\n", node(), r.IntN(2), obj, graphs[r.IntN(len(graphs))])
	}
	return b.String()
}

// symmetricNQuads returns a dataset whose blank nodes are hard to tell apart:
// a cycle or a clique of up to 5 nodes, in the default or a blank graph.
func symmetricNQuads(r *rand.Rand) string {
	n := 2 + r.IntN(4)
	graph := []string{"", " _:g"}[r.IntN(2)]
	var b strings.Builder
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if i == j || (r.IntN(2) == 0 && j != (i+1)%n) {
				continue
			}
			fmt.Fprintf(&b, "_:s%d <https://remote.example/p> _:s%d%s .\n", i, j, graph)
		}
	}
	return b.String()
}

// The canonical form of random datasets matches json-gold's.
func TestCanonicalize_SameAsJSONGoldOnRandomDatasets(t *testing.T) {
	r := rand.New(rand.NewPCG(4401, 1))
	for i := 0; i < 3000; i++ {
		src := randomNQuads(r)
		if i%3 == 0 {
			src = symmetricNQuads(r)
		}
		parse := func() *ld.RDFDataset {
			ds, err := ld.ParseNQuads(src)
			require.NoError(t, err, src)
			return ds
		}
		got, err := Canonicalize(parse(), math.MaxInt)
		require.NoError(t, err, src)
		opts := ld.NewJsonLdOptions("")
		opts.Algorithm = ld.AlgorithmURDNA2015
		opts.Format = "application/n-quads"
		gold, err := ld.NewJsonLdApi().Normalize(parse(), opts)
		require.NoError(t, err, src)
		require.Equal(t, gold, got, src)
	}
}

// The total work over the test vectors.
func TestCanonicalize_UsageOverTestVectors(t *testing.T) {
	total := 0
	for _, path := range normalizationVectors(t) {
		total += usage(t, parseInput(t, path))
	}
	require.Equal(t, 10583, total)
}

// A clone keeps its own issue order: appending to the clone and to the
// original does not change the other.
func TestIssuer_Clone(t *testing.T) {
	orig := newIssuer("_:b")
	for _, id := range []string{"x", "y", "z"} {
		orig.getID(id)
	}
	cpy := orig.clone()
	cpy.getID("c")
	orig.getID("o")
	require.Equal(t, []string{"x", "y", "z", "c"}, cpy.existingOrder)
	require.Equal(t, []string{"x", "y", "z", "o"}, orig.existingOrder)
	require.Equal(t, "_:b3", cpy.getID("c"))
	require.Equal(t, "_:b3", orig.getID("o"))
	require.False(t, orig.hasID("c"))
}
