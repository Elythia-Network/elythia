package federation_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/elythia-network/elythia/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newDeleteHook(t *testing.T) (
	*federation.NoteDeleteDeliveryHook,
	*stubEnqueuer,
	*testutil.MockUserRepository,
	*testutil.MockFollowingRepository,
	*testutil.MockUserKeypairRepository,
) {
	hook, enq, userRepo, followingRepo, keypairRepo, _ := newDeleteHookWithNotes(t)
	return hook, enq, userRepo, followingRepo, keypairRepo
}

// newDeleteHookWithNotes also wires a note repository as the renderer's
// NoteResolver so tests can control the URI of a boosted note (pure renote の
// Undo(Announce) はブースト元の URI を object に置く)。
func newDeleteHookWithNotes(t *testing.T) (
	*federation.NoteDeleteDeliveryHook,
	*stubEnqueuer,
	*testutil.MockUserRepository,
	*testutil.MockFollowingRepository,
	*testutil.MockUserKeypairRepository,
	*testutil.MockNoteRepository,
) {
	t.Helper()
	enq := &stubEnqueuer{}
	userRepo := testutil.NewMockUserRepository()
	followingRepo := testutil.NewMockFollowingRepository()
	keypairRepo := testutil.NewMockUserKeypairRepository()
	noteRepo := testutil.NewMockNoteRepository()
	urls := activitypub.NewURLBuilder("https://example.com")
	deliver := federation.NewDeliverService(enq, userRepo, followingRepo, keypairRepo, urls, nil)
	renderer := activitypub.NewRenderer(urls)
	renderer.SetNoteResolver(noteRepo)
	hook := federation.NewNoteDeleteDeliveryHook(deliver, renderer, urls, nil, nil, nil, nil)
	return hook, enq, userRepo, followingRepo, keypairRepo, noteRepo
}

func TestNoteDeleteHook_LocalAuthor(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	author := &model.User{ID: "alice", Username: "alice"}
	userRepo.Users["alice"] = author
	keypairRepo.Keypairs["alice"] = &model.UserKeypair{UserID: "alice", PrivateKey: "PEM"}
	followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}

	note := &model.Note{ID: "n1", UserID: "alice"}
	hook.OnNoteDeleted(author, note)
	require.Len(t, enq.calls, 1)

	var got map[string]any
	require.NoError(t, json.Unmarshal(enq.calls[0].Body, &got))
	assert.Equal(t, "Delete", got["type"])
	tomb, ok := got["object"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Tombstone", tomb["type"])
	assert.Equal(t, "https://example.com/notes/n1", tomb["id"])
}

func TestNoteDeleteHook_RemoteNoteURI(t *testing.T) {
	// 取り込まれたリモート note を削除する経路 (実際にはほぼ起きないが、URI
	// フォールバック分岐をカバーする)。 author=local、note.URI=remote の混乱した
	// ケースで URI フォールバックが動くか確認。
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	author := &model.User{ID: "alice", Username: "alice"}
	userRepo.Users["alice"] = author
	keypairRepo.Keypairs["alice"] = &model.UserKeypair{UserID: "alice", PrivateKey: "PEM"}
	followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}

	uri := "https://other.example/notes/x"
	note := &model.Note{ID: "n1", UserID: "alice", URI: &uri}
	hook.OnNoteDeleted(author, note)
	require.Len(t, enq.calls, 1)

	var got map[string]any
	require.NoError(t, json.Unmarshal(enq.calls[0].Body, &got))
	tomb := got["object"].(map[string]any)
	assert.Equal(t, uri, tomb["id"])
}

func TestNoteDeleteHook_RemoteAuthorSkipped(t *testing.T) {
	hook, enq, _, _, _ := newDeleteHook(t)
	host := "remote.example"
	author := &model.User{ID: "bob", Host: &host}
	hook.OnNoteDeleted(author, &model.Note{ID: "n1", UserID: "bob"})
	assert.Empty(t, enq.calls)
}

func TestNoteDeleteHook_LocalOnlySkipped(t *testing.T) {
	hook, enq, userRepo, _, _ := newDeleteHook(t)
	author := &model.User{ID: "alice"}
	userRepo.Users["alice"] = author
	note := &model.Note{ID: "n1", UserID: "alice", LocalOnly: true}
	hook.OnNoteDeleted(author, note)
	assert.Empty(t, enq.calls)
}

func TestNoteDeleteHook_NilArgs(t *testing.T) {
	hook, enq, _, _, _ := newDeleteHook(t)
	hook.OnNoteDeleted(nil, &model.Note{})
	hook.OnNoteDeleted(&model.User{}, nil)
	assert.Empty(t, enq.calls)
}

func TestNoteDeleteHook_DeliverErrorDoesNotPanic(t *testing.T) {
	hook, _, userRepo, followingRepo, _ := newDeleteHook(t)
	author := &model.User{ID: "alice"}
	userRepo.Users["alice"] = author
	// keypair なしで signerCredentials が失敗する
	followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}
	note := &model.Note{ID: "n1", UserID: "alice"}
	hook.OnNoteDeleted(author, note)
}

// public の削除は、関係の無い既知のリモートには届けない (#4432)。届くのは
// フォロワーだけ (この例ではメンションも renote / reply も無い)。
func TestNoteDeleteHook_PublicDoesNotReachUnrelatedServers(t *testing.T) {
	for _, vis := range []model.NoteVisibility{model.NoteVisibilityPublic, model.NoteVisibilityHome, model.NoteVisibilityFollowers} {
		t.Run(string(vis), func(t *testing.T) {
			hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
			hook = hook.WithRepos(userRepo, nil)
			author := &model.User{ID: "alice", Username: "alice"}
			userRepo.Users["alice"] = author
			keypairRepo.Keypairs["alice"] = &model.UserKeypair{UserID: "alice", PrivateKey: "PEM"}

			// フォロワー (shared inbox 持ち) と、フォローしていない既知リモート 2 つ
			// (他の利用者とはフォロー関係があるものも含む)。
			host := "remote.example"
			sharedInbox := "https://remote.example/inbox"
			userRepo.Users["bob"] = &model.User{ID: "bob", Host: &host, SharedInbox: &sharedInbox}
			h1, s1 := "unrelated1.example", "https://unrelated1.example/inbox"
			userRepo.Users["r1"] = &model.User{ID: "r1", Host: &h1, SharedInbox: &s1}
			h2, i2 := "unrelated2.example", "https://unrelated2.example/users/x/inbox"
			userRepo.Users["r2"] = &model.User{ID: "r2", Host: &h2, Inbox: &i2}
			userRepo.Related = map[string]bool{"bob": true, "r1": true, "r2": true}
			followingRepo.RemoteInboxes["alice"] = []string{sharedInbox}
			followingRepo.RemoteSharedInboxes[sharedInbox] = true

			hook.OnNoteDeleted(author, &model.Note{ID: "n1", UserID: "alice", Visibility: vis})

			require.Len(t, enq.calls, 1)
			assert.Equal(t, sharedInbox, enq.calls[0].Inbox)
			// **shared フラグを落とさない。** 410 Gone でインスタンス全体を suspend
			// する判定 (#1811) がこれを見る。
			assert.True(t, enq.calls[0].IsSharedInbox)
		})
	}
}

// 削除は、public の note と、編集したことのある note (public から公開範囲を
// 下げる編集をした note にもリレーへ Update を流している) だけをリレーへ送る。
// 一度もリレーへ流していない home / followers・specified・純粋なリノート
// (Announce をリレーへ流していない)・プラグインが配送先を絞った note は送らない。
func TestNoteDeleteHook_RelaysForPublicOrEditedNotes(t *testing.T) {
	src := &ruleSource{}
	renoteID := "orig"
	for _, tc := range []struct {
		name       string
		vis        model.NoteVisibility
		restricted bool
		pureRenote bool
		edited     bool
		want       int
	}{
		{"public", model.NoteVisibilityPublic, false, false, false, 1},
		{"home", model.NoteVisibilityHome, false, false, false, 0},
		{"followers", model.NoteVisibilityFollowers, false, false, false, 0},
		{"edited followers", model.NoteVisibilityFollowers, false, false, true, 0},
		{"edited home", model.NoteVisibilityHome, false, false, true, 1},
		{"specified", model.NoteVisibilitySpecified, false, false, true, 0},
		{"restricted public", model.NoteVisibilityPublic, true, false, false, 0},
		{"pure renote", model.NoteVisibilityPublic, false, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook, _, userRepo, _, keypairRepo := newDeleteHook(t)
			relay := &fakeRelayBroadcaster{}
			hook = hook.WithRepos(userRepo, nil).WithRelay(relay, src.registry(t))
			author := &model.User{ID: "alice", Username: "alice"}
			userRepo.Users["alice"] = author
			keypairRepo.Keypairs["alice"] = &model.UserKeypair{UserID: "alice", PrivateKey: "PEM"}
			src.set(nil, false)
			if tc.restricted {
				src.set(map[string]plugin.DeliveryTargets{
					"n1": {Mode: plugin.DeliveryTargetsInclude, Hosts: []string{"a.example"}},
				}, false)
			}

			note := &model.Note{ID: "n1", UserID: "alice", Visibility: tc.vis}
			if tc.pureRenote {
				note.RenoteID = &renoteID
			}
			if tc.edited {
				edited := time.Now()
				note.UpdatedAt = &edited
			}
			hook.OnNoteDeleted(author, note)

			require.Len(t, relay.calls, tc.want)
			if tc.want > 0 {
				assert.Equal(t, "alice", relay.calls[0].SignerID)
				raw, err := json.Marshal(relay.calls[0].Activity)
				require.NoError(t, err)
				assert.Contains(t, string(raw), `"type":"Delete"`)
			}
		})
	}
}

// Public / Home / Followers は同じくフォロワーだけ (メンションも renote / reply も
// 無いとき)。
func TestNoteDeleteHook_NonPublicStaysFollowersOnly(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	hook = hook.WithRepos(userRepo, nil)

	author := &model.User{ID: "alice", Username: "alice"}
	userRepo.Users["alice"] = author
	keypairRepo.Keypairs["alice"] = &model.UserKeypair{UserID: "alice", PrivateKey: "PEM"}
	otherHost := "other.example"
	otherInbox := "https://other.example/users/x/inbox"
	userRepo.Users["carol"] = &model.User{ID: "carol", Host: &otherHost, Inbox: &otherInbox}
	followingRepo.RemoteInboxes["alice"] = []string{"https://remote.example/inbox"}

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice", Visibility: model.NoteVisibilityFollowers,
	})

	require.Len(t, enq.calls, 1)
	assert.Equal(t, "https://remote.example/inbox", enq.calls[0].Inbox)
}

// seedDeleteSigner registers a local author with a keypair so DeliverService can
// sign, plus a remote follower inbox.
func seedDeleteSigner(t *testing.T, userRepo *testutil.MockUserRepository, keypairRepo *testutil.MockUserKeypairRepository) *model.User {
	t.Helper()
	author := &model.User{ID: "alice", Username: "alice"}
	userRepo.Users["alice"] = author
	keypairRepo.Keypairs["alice"] = &model.UserKeypair{UserID: "alice", PrivateKey: "PEM"}
	return author
}

func seedRemoteRecipient(userRepo *testutil.MockUserRepository, id, host, inbox string) {
	h := host
	in := inbox
	userRepo.Users[id] = &model.User{ID: id, Username: id, Host: &h, Inbox: &in}
}

// 純粋リノート (ブースト) の取り消しは Delete(Tombstone) では連合しない。受信側は
// Announce を `uri = <noteURI>/activity` で保存するのに対し Tombstone の id は
// `/activity` の付かない note URI なので一致しない。upstream と同じく
// Undo(Announce) を出す。
func TestNoteDeleteHook_PureRenoteSendsUndoAnnounce(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}
	targetURI := "https://remote.example/notes/orig"
	noteRepo.Notes["orig"] = &model.Note{ID: "orig", UserID: "bob", URI: &targetURI}

	renoteID := "orig"
	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice", RenoteID: &renoteID,
		Visibility: model.NoteVisibilityPublic,
	})

	require.Len(t, enq.calls, 1)
	var got map[string]any
	require.NoError(t, json.Unmarshal(enq.calls[0].Body, &got))
	assert.Equal(t, "Undo", got["type"], "pure renote の削除は Undo(Announce)")
	inner, ok := got["object"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Announce", inner["type"])
	assert.Equal(t, "https://example.com/notes/n1/activity", inner["id"],
		"Announce id は受信側が renote の uri として保存した値と一致させる")
	assert.Equal(t, targetURI, inner["object"], "object はブースト元の URI")
}

// text 付き renote (引用) は pure renote ではないので従来どおり Delete。
func TestNoteDeleteHook_QuoteRenoteStillSendsDelete(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}
	targetURI := "https://remote.example/notes/orig"
	noteRepo.Notes["orig"] = &model.Note{ID: "orig", UserID: "bob", URI: &targetURI}

	renoteID := "orig"
	text := "quoting"
	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice", RenoteID: &renoteID, Text: &text,
		Visibility: model.NoteVisibilityPublic,
	})

	require.Len(t, enq.calls, 1)
	var got map[string]any
	require.NoError(t, json.Unmarshal(enq.calls[0].Body, &got))
	assert.Equal(t, "Delete", got["type"])
}

// 引用元・リノート元の作者には、フォロワーでなくても削除を届ける (#4432)。作成時に
// Create / Announce を直接送っているので、届けないと引用が相手に残る。
func TestNoteDeleteHook_ReachesQuotedOrRenotedAuthor(t *testing.T) {
	for _, quote := range []bool{true, false} {
		hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
		hook = hook.WithRepos(userRepo, nil)
		author := seedDeleteSigner(t, userRepo, keypairRepo)
		followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}
		seedRemoteRecipient(userRepo, "bob", "quoted.example", "https://quoted.example/inbox")
		targetURI := "https://quoted.example/notes/orig"
		noteRepo.Notes["orig"] = &model.Note{ID: "orig", UserID: "bob", URI: &targetURI}

		renoteID, bobID := "orig", "bob"
		note := &model.Note{ID: "n1", UserID: "alice", RenoteID: &renoteID, RenoteUserID: &bobID,
			Visibility: model.NoteVisibilityPublic}
		if quote {
			text := "quoting"
			note.Text = &text
		}
		hook.OnNoteDeleted(author, note)

		inboxes := []string{}
		for _, c := range enq.calls {
			inboxes = append(inboxes, c.Inbox)
		}
		assert.ElementsMatch(t, []string{"https://r.example/inbox", "https://quoted.example/inbox"}, inboxes, "quote=%v", quote)
	}
}

// specified な pure renote は Announce 自体を連合していない (#1886) ので、
// 取り消す対象も無い。
func TestNoteDeleteHook_PureRenoteSpecifiedNotDelivered(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	// **userRepo を配線してから見る。** 配線しないと directInboxes が常に空を
	// 返すので、skip を外しても配送が起きず検査が空振りする。
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{"https://r.example/inbox"}
	noteRepo.Notes["orig"] = &model.Note{ID: "orig", UserID: "bob"}
	seedRemoteRecipient(userRepo, "dmpeer", "dmpeer.example", "https://dmpeer.example/inbox")

	renoteID := "orig"
	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice", RenoteID: &renoteID,
		Visibility:     model.NoteVisibilitySpecified,
		VisibleUserIDs: model.StringArray{"dmpeer"},
	})
	assert.Empty(t, enq.calls)
}

// DM の Delete は宛先へ届かなければ意味が無い。宛先はフォロワーとは限らない。
func TestNoteDeleteHook_SpecifiedReachesRecipientsNotFollowers(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followerInbox := "https://follower.example/inbox"
	followingRepo.RemoteInboxes["alice"] = []string{followerInbox}
	dmInbox := "https://dmpeer.example/users/bob/inbox"
	seedRemoteRecipient(userRepo, "dmpeer", "dmpeer.example", dmInbox)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility:     model.NoteVisibilitySpecified,
		VisibleUserIDs: model.StringArray{"dmpeer"},
	})

	require.Len(t, enq.calls, 1, "宛先のみ (フォロワーには送らない)")
	assert.Equal(t, dmInbox, enq.calls[0].Inbox)
}

// followers 可視性でメンションされたリモート user は Create を直接受け取って
// いる (note_delivery_hook の deliverToDirectRecipients) ので、Delete も直接
// 届けないと相手側に残り続ける。
func TestNoteDeleteHook_FollowersVisibilityReachesMentionedNonFollower(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followerInbox := "https://follower.example/inbox"
	followingRepo.RemoteInboxes["alice"] = []string{followerInbox}
	mentionInbox := "https://mentioned.example/users/carol/inbox"
	seedRemoteRecipient(userRepo, "carol", "mentioned.example", mentionInbox)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilityFollowers,
		Mentions:   model.StringArray{"carol"},
	})

	inboxes := map[string]int{}
	for _, c := range enq.calls {
		inboxes[c.Inbox]++
	}
	assert.Equal(t, 1, inboxes[mentionInbox], "メンション先にも届く")
	assert.Equal(t, 1, inboxes[followerInbox], "フォロワーにも届く")
	assert.Len(t, enq.calls, 2)
}

// direct とフォロワーで同じ inbox を共有していても 2 回送らない。
func TestNoteDeleteHook_DirectAndFollowerInboxNotDuplicated(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	shared := "https://mentioned.example/inbox"
	followingRepo.RemoteInboxes["alice"] = []string{shared}
	seedRemoteRecipient(userRepo, "carol", "mentioned.example", shared)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilityFollowers,
		Mentions:   model.StringArray{"carol"},
	})
	require.Len(t, enq.calls, 1)
	assert.Equal(t, shared, enq.calls[0].Inbox)
}

// ローカルユーザー宛の DM は連合配送が要らない (宛先が全員ローカルなら 0 件)。
func TestNoteDeleteHook_SpecifiedLocalRecipientsOnly(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{"https://follower.example/inbox"}
	// inbox 列を持たせても送らない (local user は Host == nil で判定する)。
	localInbox := "https://example.com/users/localpeer/inbox"
	userRepo.Users["localpeer"] = &model.User{ID: "localpeer", Username: "localpeer", Inbox: &localInbox}

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility:     model.NoteVisibilitySpecified,
		VisibleUserIDs: model.StringArray{"localpeer"},
	})
	assert.Empty(t, enq.calls)
}

// --- #2995: renote / reply したリモート user へも届ける ---

// seedRenoterNote records a remote note that renotes or replies to targetID so
// the hook's note repository lookup finds its author.
func seedRenoterNote(noteRepo *testutil.MockNoteRepository, id, userID, host, targetID string, isReply bool) {
	t := targetID
	n := &model.Note{ID: id, UserID: userID, UserHost: &host}
	if isReply {
		n.ReplyID = &t
	} else {
		n.RenoteID = &t
	}
	noteRepo.Notes[id] = n
}

// **この issue (#2995) の中核。** フォローしていないリモート user が renote した
// followers 限定ノートを消すと、フォロワー配送では相手に届かず、削除したはずの
// ノートが相手のサーバーに残り続ける。
func TestNoteDeleteHook_FollowersVisibilityReachesRenoterNonFollower(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, noteRepo)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followerInbox := "https://follower.example/inbox"
	followingRepo.RemoteInboxes["alice"] = []string{followerInbox}
	renoterInbox := "https://renoter.example/users/dave/inbox"
	seedRemoteRecipient(userRepo, "dave", "renoter.example", renoterInbox)
	seedRenoterNote(noteRepo, "rn1", "dave", "renoter.example", "n1", false)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilityFollowers,
	})

	inboxes := map[string]int{}
	for _, c := range enq.calls {
		inboxes[c.Inbox]++
	}
	assert.Equal(t, 1, inboxes[renoterInbox], "renote した非フォロワーに届かない")
	assert.Equal(t, 1, inboxes[followerInbox], "フォロワーにも届く")
	assert.Len(t, enq.calls, 2)
}

// **DM では renote / reply した相手を宛先にしない。** inbound の reply は
// 可視性を見ずに `replyId` を結ぶので、敵対的な host が任意のローカル note id を
// `replyId` に書いた note を投げておくだけで、「その DM が存在し、いつ誰に
// 消されたか」を Delete の配送で確かめられてしまう。正当な返信者は元から
// `visibleUserIDs` に居るので、届く相手は減らない。
func TestNoteDeleteHook_SpecifiedDoesNotReachNonRecipientReplier(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, noteRepo)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{"https://follower.example/inbox"}
	// 宛先ではないのに reply 行だけを持っている相手。
	seedRemoteRecipient(userRepo, "mallory", "evil.example", "https://evil.example/users/mallory/inbox")
	seedRenoterNote(noteRepo, "rp1", "mallory", "evil.example", "n1", true)
	// 宛先の相手にはもちろん届く。
	recipientInbox := "https://recipient.example/users/erin/inbox"
	seedRemoteRecipient(userRepo, "erin", "recipient.example", recipientInbox)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility:     model.NoteVisibilitySpecified,
		VisibleUserIDs: model.StringArray{"erin"},
	})

	require.Len(t, enq.calls, 1, "宛先でない相手に DM の Delete を配っている")
	assert.Equal(t, recipientInbox, enq.calls[0].Inbox)
}

// フォロワーかつ renote 者でも 1 回だけ。**renote だけの相手には別途届く**ので、
// この 2 つを同じテストで見る (片方だけだと「機能を丸ごと消しても緑」になる)。
func TestNoteDeleteHook_RenoterWhoIsAlsoFollowerNotDuplicated(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, noteRepo)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	shared := "https://renoter.example/inbox"
	followingRepo.RemoteInboxes["alice"] = []string{shared}
	// フォロワーでもある renote 者 (inbox はフォロワー配送と同じ)。
	seedRemoteRecipient(userRepo, "dave", "renoter.example", shared)
	seedRenoterNote(noteRepo, "rn1", "dave", "renoter.example", "n1", false)
	// フォローしていない renote 者 (この分は renote 経路でしか届かない)。
	onlyRenoter := "https://other.example/users/frank/inbox"
	seedRemoteRecipient(userRepo, "frank", "other.example", onlyRenoter)
	seedRenoterNote(noteRepo, "rn2", "frank", "other.example", "n1", false)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilityFollowers,
	})

	inboxes := map[string]int{}
	for _, c := range enq.calls {
		inboxes[c.Inbox]++
	}
	assert.Equal(t, 1, inboxes[shared], "フォロワーかつ renote 者へ 2 回送っている")
	assert.Equal(t, 1, inboxes[onlyRenoter], "renote しかしていない相手に届かない")
	assert.Len(t, enq.calls, 2)
}

// **引けなくても他の宛先は配る。** ここで諦めると、元から届いていたメンション先への
// Delete まで道連れになる。
func TestNoteDeleteHook_RenoteLookupFailureStillDeliversMentions(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, noteRepo)
	noteRepo.ListRenoteOrReplyErr = assert.AnError
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{}
	mentionInbox := "https://mentioned.example/users/carol/inbox"
	seedRemoteRecipient(userRepo, "carol", "mentioned.example", mentionInbox)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilitySpecified,
		Mentions:   model.StringArray{"carol"},
	})
	require.Len(t, enq.calls, 1)
	assert.Equal(t, mentionInbox, enq.calls[0].Inbox)
}

// note repository 未配線では従来どおり (メンション先と DM 宛先だけ)。
func TestNoteDeleteHook_WithoutNoteRepoSkipsRenoters(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	followingRepo.RemoteInboxes["alice"] = []string{}
	seedRemoteRecipient(userRepo, "dave", "renoter.example", "https://renoter.example/users/dave/inbox")
	seedRenoterNote(noteRepo, "rn1", "dave", "renoter.example", "n1", false)

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilityFollowers,
	})
	assert.Empty(t, enq.calls)
}

// **sharedInbox を持つフォロワーでも 1 通であること (敵対的レビュー)。**
//
// `seedRemoteRecipient` は `SharedInbox` を設定しないので、既存の dedup テストは
// 「direct と follower が同じ URL」という現実には起きにくい形しか見ていなかった。
// **実際の `ListRemoteFollowerInboxes` は `COALESCE(NULLIF(sharedInbox,”), inbox)`
// を返す**ので、direct 側が個別 inbox を使うと URL が食い違い、exclude が
// 効かずに 2 通届く。
func TestNoteDeleteHook_SharedInboxFollower_Deduped(t *testing.T) {
	hook, enq, userRepo, followingRepo, keypairRepo := newDeleteHook(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)

	const shared = "https://mentioned.example/inbox"
	// carol はメンション先かつフォロワー。個別 inbox と sharedInbox の両方を持つ
	// (リモートの通常の形)。
	h := "mentioned.example"
	in := "https://mentioned.example/users/carol/inbox"
	s := shared
	userRepo.Users["carol"] = &model.User{
		ID: "carol", Username: "carol", Host: &h, Inbox: &in, SharedInbox: &s,
	}
	// フォロワー側は sharedInbox を返す (repository の COALESCE と同じ)。
	followingRepo.RemoteInboxes["alice"] = []string{shared}

	hook.OnNoteDeleted(author, &model.Note{
		ID: "n1", UserID: "alice",
		Visibility: model.NoteVisibilityFollowers,
		Mentions:   model.StringArray{"carol"},
	})
	require.Len(t, enq.calls, 1,
		"sharedInbox を持つフォロワー宛に同じ Delete が 2 通出ている (exclude が効いていない)")
	assert.Equal(t, shared, enq.calls[0].Inbox)
}

// DM (specified) の引用では、宛先でない引用元の作者に削除を送らない (宛先でない
// 相手に DM の URI を見せない)。
func TestNoteDeleteHook_SpecifiedQuoteDoesNotReachQuotedAuthor(t *testing.T) {
	hook, enq, userRepo, _, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, nil)
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	seedRemoteRecipient(userRepo, "bob", "quoted.example", "https://quoted.example/inbox")
	seedRemoteRecipient(userRepo, "dmpeer", "dmpeer.example", "https://dmpeer.example/inbox")
	noteRepo.Notes["orig"] = &model.Note{ID: "orig", UserID: "bob"}
	renoteID, bobID, text := "orig", "bob", "quoting"
	hook.OnNoteDeleted(author, &model.Note{ID: "n1", UserID: "alice", RenoteID: &renoteID, RenoteUserID: &bobID, Text: &text,
		Visibility: model.NoteVisibilitySpecified, VisibleUserIDs: model.StringArray{"dmpeer"}})
	inboxes := []string{}
	for _, c := range enq.calls {
		inboxes = append(inboxes, c.Inbox)
	}
	assert.Equal(t, []string{"https://dmpeer.example/inbox"}, inboxes)
}

// プラグインが配送先を絞った引用は、外したホストの引用元の作者へ削除を送らない
// (Create も送っていない)。
func TestNoteDeleteHook_RestrictedQuoteSkipsExcludedQuotedAuthor(t *testing.T) {
	src := &ruleSource{}
	hook, enq, userRepo, _, keypairRepo, noteRepo := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, nil).WithRelay(&fakeRelayBroadcaster{}, src.registry(t))
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	seedRemoteRecipient(userRepo, "bob", "quoted.example", "https://quoted.example/inbox")
	seedRemoteRecipient(userRepo, "carol", "a.example", "https://a.example/inbox")
	noteRepo.Notes["orig"] = &model.Note{ID: "orig", UserID: "bob"}
	src.set(map[string]plugin.DeliveryTargets{
		"n1": {Mode: plugin.DeliveryTargetsInclude, Hosts: []string{"a.example"}},
	}, false)
	renoteID, bobID, text := "orig", "bob", "quoting"
	hook.OnNoteDeleted(author, &model.Note{ID: "n1", UserID: "alice", RenoteID: &renoteID, RenoteUserID: &bobID, Text: &text,
		Mentions: model.StringArray{"carol"}, Visibility: model.NoteVisibilityPublic})
	inboxes := []string{}
	for _, c := range enq.calls {
		inboxes = append(inboxes, c.Inbox)
	}
	assert.Equal(t, []string{"https://a.example/inbox"}, inboxes)
}

// プラグインの照会に失敗しても、直接の宛先には削除を届ける (Create を受け取って
// いる相手に本文が残らないように)。リレーには送らない。
func TestNoteDeleteHook_RuleUnavailableStillReachesDirectRecipients(t *testing.T) {
	src := &ruleSource{}
	relay := &fakeRelayBroadcaster{}
	hook, enq, userRepo, _, keypairRepo, _ := newDeleteHookWithNotes(t)
	hook = hook.WithRepos(userRepo, nil).WithRelay(relay, src.registry(t))
	author := seedDeleteSigner(t, userRepo, keypairRepo)
	seedRemoteRecipient(userRepo, "carol", "mentioned.example", "https://mentioned.example/inbox")
	src.set(nil, true)
	hook.OnNoteDeleted(author, &model.Note{ID: "n1", UserID: "alice", Mentions: model.StringArray{"carol"},
		Visibility: model.NoteVisibilityPublic})
	inboxes := []string{}
	for _, c := range enq.calls {
		inboxes = append(inboxes, c.Inbox)
	}
	assert.Equal(t, []string{"https://mentioned.example/inbox"}, inboxes)
	assert.Empty(t, relay.calls)
}
