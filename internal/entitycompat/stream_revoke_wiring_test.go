package entitycompat

import "testing"

// 資格情報の失効で /streaming の接続を閉じる経路は、publish 側 (各 handler) と
// 購読側 (stream.Manager) の両方が揃って初めて効く。
//
// **handler 側は構築子の必須の引数 (i・oauth は #3827、admin は #3823) で、nil を渡す形は
// TestBuiltHandlersHaveNoNilDependencies が見るが、購読側は見ない。**
// `SubscribeStreamRevoke` を落としても publish は成功し、ビルドもテストも通るまま
// どの接続も閉じなくなる。失効した token の WebSocket が通知・DM を受け取り続ける
// 状態へ黙って戻るので、配線の 1 行をここで固定する。
func TestStreamRevokeIsWired(t *testing.T) {
	assertWired(t, serverPkg, "streamManager.SubscribeStreamRevoke()",
		"失効した token / 凍結・削除した利用者の WebSocket が閉じなくなる。publish は成功するのでエラーも出ない")
	assertWired(t, serverPkg, "stream.NewStreamRevokePublisher(streamPubSub, streamManager)",
		"失効を他プロセスの stream.Manager へ配れなくなる / publish が失敗したとき自プロセスの接続も閉じなくなる")
	// 上の構築の行は buildStream の中にある (#3692)。setupRoutes が handler へ配るのも、
	// 購読を始める manager も別名なので、構築から別名までの段も照合する。上の行だけだと、
	// setupRoutes の別名を別の publisher や manager に書き換えても緑のまま通る
	// (docs/architecture.md 4.2)。別名は buildStream の戻り値を受けた変数 streamSvcs から
	// 取る形にしてあり、別名を buildStream の呼び出しより前に書くとコンパイルが通らない。
	// 照合もその形で行う。
	assertWired(t, serverPkg, "streamRevokePublisher: streamRevokePublisher",
		"buildStream が作った revoke publisher を stream に入れていない。")
	assertWired(t, serverPkg, "streamManager: streamManager",
		"buildStream が作った manager (revoke publisher が閉じる側) を stream に入れていない。")
	// buildStream は #3827 から Packer と manager の 4 つの lookup も受ける。引数まで含めて
	// 照合する (呼び出しは buildHandlers の直前)。
	assertWired(t, serverPkg, "streamSvcs := buildStream(streamPubSub, idGen, entityPacker, "+
		"&hardMuteLookupAdapter{userRepo: userRepo}, "+
		"&muteBlockSnapshotAdapter{muting: streamRelations.muting, blocking: streamRelations.blocking, "+
		"renoteMuting: streamRelations.renoteMuting, channelMuting: streamRelations.channelMuting, userRepo: userRepo}, "+
		"roleService, func() string { return metaUGCVisibility(metaRepo) })",
		"setupRoutes が buildStream の stream の部品を使っていない。")
	assertWired(t, serverPkg, "w.stream = streamSvcs",
		"buildStream の stream の部品を wiring に入れていない。")
	assertWired(t, serverPkg, "streamRevokePublisher := streamSvcs.streamRevokePublisher",
		"handler へ配る revoke publisher が buildStream で作ったものでなくなる。")
	assertWired(t, serverPkg, "streamManager := streamSvcs.streamManager",
		"失効を購読する manager が、revoke publisher が自プロセスで閉じる manager と別物になる。")
	assertWired(t, serverPkg, "streamManager.OnStreamRevoke(s.auth.InvalidateTokensForUserLocally)",
		"Web ノードが複数あると、失効を処理したノード以外の tokenCache に旧 token が残り、閉じた接続がそこへ再接続して無期限に残る")
	assertWired(t, serverPkg, "cachebus.ConnectAuth(s.auth, internalPubSub, idGen.Generate(time.Now()))",
		"tokenCache を捨てた利用者が他のプロセスへ伝わらず、そのプロセスでは TTL の間古いまま (#3664)")
	assertWired(t, serverPkg, "streamManager.SetRevokeRecheckDelay(middleware.AuthCacheTTL + 5*time.Second)",
		"2 回目の閉じ処理が tokenCache の TTL より前に走り、無効化を追い越して積まれた entry で張り直した接続が残る")
}

// The relation lists a streaming connection holds are read from the primary
// (#4644). The snapshot test builds the adapters itself, so this pins that the
// server hands those repositories to the manager.
//
// 普通の repository に戻しても、レプリカの無い構成とほかのテストでは動きが変わらない。
func TestStreamRelationListsReadThePrimary(t *testing.T) {
	assertWired(t, serverPkg, "streamManager.SetFollowingSnapshotLookup(&followingSnapshotAdapter{repo: streamRelations.following})",
		"フォローの一覧がレプリカを読み、変更前のまま接続に残りうる")
	assertWired(t, serverPkg, "streamRelations: newStreamRelationRepos(s.db, s.relationCache)",
		"接続が持つ関係の一覧を、主のDBから読むrepositoryで作っていない")
}

// The lookups that decide whether a streaming subscription is accepted read the
// primary (#4648). The replica test builds the channels itself, so this pins
// that the server hands those repositories to them.
func TestStreamSubscriptionChecksReadThePrimary(t *testing.T) {
	const refused = "作った直後の行をレプリカで探して購読を断り、開き直すまで更新が届かなくなる"
	for _, wiring := range []string{
		"streamSubscriptions: newStreamSubscriptionRepos(s.db)",
		"streamManager.SetNoteVisibilityChecker(newStreamNoteVisibility(noteQueryService, streamSubscriptions, s.config.DBReplications && len(s.config.DBSlaves) > 0))",
		"chatService.SetRoomAccessRepo(streamSubscriptions.chat)",
		"streamAntennas := streamSubscriptions.antennas",
		"streamUserLists := streamSubscriptions.userLists",
		"streamClips := streamSubscriptions.clips",
		"antennas: streamAntennas",
		"userLists: streamUserLists",
		"clips: streamClips",
	} {
		assertWired(t, serverPkg, wiring, refused)
	}
}
