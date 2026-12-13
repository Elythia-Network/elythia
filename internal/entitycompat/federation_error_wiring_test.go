package entitycompat

import "testing"

// 連合の失敗をまとめて書く仕組みが、記録する 4 か所に渡っていること (#4419)。
// setter で渡すので、消えても組み立ては通り、記録だけが黙って止まる。
func TestFederationErrorRecorderIsWired(t *testing.T) {
	for _, c := range []struct{ code, symptom string }{
		{"fedErrBuffer := federrlog.NewBuffer(repository.NewFederationErrorRepository(s.db), idGen, time.Minute)",
			"連合の失敗を書く先が無くなる (#4419)"},
		{`s.addStartCloser(context.Background(), "fedErrBuffer", fedErrBuffer)`,
			"連合の失敗が DB に書かれないまま溜まり続ける (#4419)"},
		{"federationResolver.SetFederationErrorRecorder(fedErrBuffer)",
			"公開鍵の取得の失敗が記録されなくなる (#4419)"},
		{"deliverProcessor.SetFederationErrorRecorder(fedErrBuffer)",
			"送信の失敗 (401・403・5xx・接続の失敗) が記録されなくなる (#4419)"},
		{"inboxProcessor.SetFederationErrorRecorder(fedErrBuffer)",
			"受信の worker の失敗 (署名・処理) が記録されなくなる (#4419)"},
		{"inboxProcessor.SetFederationErrorLocalUsers(federationResolver)",
			"受信の失敗にこちらの利用者 (個人の inbox の持ち主) が残らなくなる (#4419)"},
		{"inboxHandler.SetFederationErrorRecorder(fedErrBuffer)",
			"受付で断った受信 (digest の不一致・日時のずれなど) が記録されなくなる (#4419)"},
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
