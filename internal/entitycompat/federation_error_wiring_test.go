package entitycompat

import "testing"

// 連合の失敗をまとめて書く仕組みが、DB へ書く先と起動・停止に組み込まれていること (#4419)。
// setter で渡すので、消えても組み立ては通り、記録だけが黙って止まる。
func TestFederationErrorRecorderIsWired(t *testing.T) {
	for _, c := range []struct{ code, symptom string }{
		{"fedErrBuffer := federrlog.NewBuffer(repository.NewFederationErrorRepository(s.db), idGen, time.Minute)",
			"連合の失敗を書く先が無くなる (#4419)"},
		{`s.addStartCloser(context.Background(), "fedErrBuffer", fedErrBuffer)`,
			"連合の失敗が DB に書かれないまま溜まり続ける (#4419)"},
	} {
		assertWired(t, serverPkg, c.code, c.symptom)
	}
}

// 連合の失敗の記録を、毎日の掃除が 7 日で消すこと (#4419)。
func TestFederationErrorRetentionIsWired(t *testing.T) {
	assertWired(t, serverPkg,
		"cleanGenericProcessor.SetFederationErrorPruner(repository.NewFederationErrorRepository(s.db))",
		"連合の失敗の記録が永久に残る (#4419)")
}
