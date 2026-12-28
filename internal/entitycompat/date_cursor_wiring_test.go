package entitycompat

import "testing"

// A date in the request becomes an ID of the configured method (#4643). Three
// handlers take the generator through a setter, and this pins that it is the
// one the server makes its IDs with.
//
// 渡し忘れ (nil) は TestBuiltHandlersHaveNoNilDependencies も見る。ここでは、
// 別の方式の生成器との取り違えを拾う。
func TestDateCursorGeneratorsAreWired(t *testing.T) {
	for _, h := range []string{"federationHandler", "followingHandler", "hashtagsHandler"} {
		assertWired(t, serverPkg, h+".SetIDGen(idGen)",
			"日付を指定した一覧が、設定された ID の方式で絞れない")
	}
}
