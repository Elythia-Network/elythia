package entity

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/core/notification"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

func TestPackNotification_NilInput(t *testing.T) {
	assert.Nil(t, currentPacker().PackNotification(nil, nil, nil, nil, nil, nil))
}

func TestPackNotification_FollowType_WithUser(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	nid := idGen.Generate(time.Now())
	n := &notification.Notification{
		ID:         nid,
		CreatedAt:  time.Date(2026, 4, 19, 12, 0, 0, 0, time.UTC),
		Type:       notification.TypeFollow,
		NotifierID: "u_bob",
	}
	user := &model.User{ID: "u_bob", Username: "bob", UsernameLower: "bob"}
	out := currentPacker().PackNotification(n, user, nil, idGen, nil, nil)
	assert.Equal(t, nid, out["id"])
	assert.Equal(t, "2026-04-19T12:00:00.000Z", out["createdAt"])
	assert.Equal(t, "follow", out["type"])
	// userId はnotifierIdから取る (TS互換)
	assert.Equal(t, "u_bob", out["userId"])
	// user は packed UserLite
	u, ok := out["user"].(UserLite)
	assert.True(t, ok)
	assert.Equal(t, "bob", u.Username)
	// note はfollowタイプでは無い
	_, hasNote := out["note"]
	assert.False(t, hasNote)
}

func TestPackNotification_ReactionType_WithNote(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	nid := idGen.Generate(time.Now())
	noteID := idGen.Generate(time.Now())
	n := &notification.Notification{
		ID:         nid,
		CreatedAt:  time.Now(),
		Type:       notification.TypeReaction,
		NotifierID: "u_alice",
		NoteID:     noteID,
		Reaction:   ":smile:",
	}
	user := &model.User{ID: "u_alice", Username: "alice"}
	note := &model.Note{ID: noteID, UserID: "u_me", Text: ptrStr("hi")}
	out := currentPacker().PackNotification(n, user, note, idGen, nil, nil)
	assert.Equal(t, "reaction", out["type"])
	assert.Equal(t, "u_alice", out["userId"])
	assert.Equal(t, ":smile:", out["reaction"])
	// note は packed で返る
	_, hasNote := out["note"]
	assert.True(t, hasNote)
}

func TestPackNotification_PollVote_WithChoice(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	choice := 2
	n := &notification.Notification{
		ID:         "x",
		CreatedAt:  time.Now(),
		Type:       notification.TypePollVote,
		NotifierID: "u_voter",
		NoteID:     "n1",
		Choice:     &choice,
	}
	out := currentPacker().PackNotification(n, nil, nil, idGen, nil, nil)
	assert.Equal(t, 2, out["choice"])
	// user / note は nil なので含まれない
	_, hasUser := out["user"]
	assert.False(t, hasUser)
	_, hasNote := out["note"]
	assert.False(t, hasNote)
}

func TestPackNotification_PopulatesInstanceOnUser(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	remoteHost := "remote.example"
	themeColor := "#cafe00"
	instLookup := &stubInstanceLookup{data: map[string]*model.Instance{
		remoteHost: {Host: remoteHost, ThemeColor: &themeColor},
	}}

	n := &notification.Notification{
		ID:         "x",
		CreatedAt:  time.Now(),
		Type:       notification.TypeRenote,
		NotifierID: "u_remote",
	}
	user := &model.User{ID: "u_remote", Username: "remote", Host: &remoteHost}

	out := currentPacker().PackNotification(n, user, nil, idGen, instLookup, nil)

	u, ok := out["user"].(UserLite)
	require.True(t, ok)
	require.NotNil(t, u.Instance, "user.instance must be set for remote notifier")
	assert.Equal(t, themeColor, *u.Instance.ThemeColor)
}

func TestPackNotification_ExtraFields_Merged(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:        "x",
		CreatedAt: time.Now(),
		Type:      notification.TypeExportCompleted,
		Extra:     map[string]any{"fileId": "df_1"},
	}
	out := currentPacker().PackNotification(n, nil, nil, idGen, nil, nil)
	assert.Equal(t, "df_1", out["fileId"])
}

// #1249 以前に永続化された exportCompleted 通知は exportedEntity に mk-go 内部値
// (plural / kebab) を持つ。misskey_dart の enum decode を落とさないよう read 時に
// singular / camelCase へ正規化する (#1391)。
func TestPackNotification_NormalizesExportedEntity(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	cases := map[string]string{
		"notes":         "note",
		"favorites":     "favorite",
		"user-lists":    "userList",
		"antennas":      "antenna",
		"clips":         "clip",
		"mute":          "muting",
		"custom-emojis": "customEmoji",
		// already-canonical / unknown はそのまま。
		"note":      "note",
		"following": "following",
		"blocking":  "blocking",
		"weird":     "weird",
	}
	for stored, want := range cases {
		n := &notification.Notification{
			ID:        "x",
			CreatedAt: time.Now(),
			Type:      notification.TypeExportCompleted,
			Extra:     map[string]any{"exportedEntity": stored, "fileId": "df_1"},
		}
		out := currentPacker().PackNotification(n, nil, nil, idGen, nil, nil)
		assert.Equal(t, want, out["exportedEntity"], "stored=%q", stored)
		assert.Equal(t, "df_1", out["fileId"], "stored=%q: other extra fields preserved", stored)
	}
}

func ptrStr(s string) *string { return &s }

// PackNotifications は N 件の通知を pack しても InstanceLookup を 1 回 /
// EmojiLookup は host 数分しか叩かないことを確認する (#428 N+1 解消)。
// 単品 PackNotification を loop で呼ぶと 1 件あたり 2 + 2 (note 用 +
// user 用) クエリ発生するため、20 件で 80 クエリにふくらむ前提を防ぐ。
func TestPackNotifications_BatchesResolvers(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	hostA := "a.example"
	hostB := "b.example"
	themeColor := "#cafe00"
	instLookup := &stubInstanceLookup{data: map[string]*model.Instance{
		hostA: {Host: hostA, ThemeColor: &themeColor},
		hostB: {Host: hostB, ThemeColor: &themeColor},
	}}
	emojiLookup := &stubEmojiLookup{data: map[string][]*model.Emoji{}}

	// 3 件の通知: 同じ host を含む / 別 host / local の混在で host 集約も確認。
	mkItem := func(id string, host *string) NotificationItem {
		u := &model.User{ID: "u" + id, Username: "u" + id, UsernameLower: "u" + id, Host: host}
		return NotificationItem{
			N: &notification.Notification{
				ID: id, CreatedAt: time.Now(), Type: notification.TypeFollow, NotifierID: "u" + id,
			},
			User: u,
		}
	}
	items := []NotificationItem{
		mkItem("n1", &hostA),
		mkItem("n2", &hostA),
		mkItem("n3", &hostB),
	}

	out, err := currentPacker().PackNotifications(items, idGen, instLookup, emojiLookup)
	require.NoError(t, err)
	require.Len(t, out, 3)

	assert.Len(t, instLookup.calls, 1, "InstanceResolver は 1 batch fetch のみ")
	// host は a/b の 2 つ uniq 化されている。
	assert.ElementsMatch(t, []string{hostA, hostB}, instLookup.calls[0])

	// remote user の Instance が乗っていることだけ抜き取り検証。
	for _, item := range out {
		u, ok := item["user"].(UserLite)
		require.True(t, ok)
		require.NotNil(t, u.Instance)
		assert.Equal(t, themeColor, *u.Instance.ThemeColor)
	}
}

// item 内で N == nil な要素は skip され、残りは入力順序を保つことを確認。
func TestPackNotifications_SkipsNilNotifications(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	items := []NotificationItem{
		{N: &notification.Notification{ID: "x1", CreatedAt: time.Now(), Type: notification.TypeFollow}},
		{N: nil},
		{N: &notification.Notification{ID: "x2", CreatedAt: time.Now(), Type: notification.TypeFollow}},
	}
	out, err := currentPacker().PackNotifications(items, idGen, nil, nil)
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, "x1", out[0]["id"])
	assert.Equal(t, "x2", out[1]["id"])
}

// note を持つ通知も 1 batch で resolve されることを確認 (note.user の Instance
// と top-level notifier の Instance が同じ host でも fetch は 1 回)。
func TestPackNotifications_NoteAndUserShareInstanceFetch(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	host := "remote.example"
	themeColor := "#abcdef"
	instLookup := &stubInstanceLookup{data: map[string]*model.Instance{
		host: {Host: host, ThemeColor: &themeColor},
	}}

	notifier := &model.User{ID: "u_a", Username: "a", UsernameLower: "a", Host: &host}
	noteAuthor := &model.User{ID: "u_b", Username: "b", UsernameLower: "b", Host: &host}
	note := &model.Note{ID: "n_1", UserID: "u_b", User: noteAuthor, Text: ptrStr("hi")}

	n := &notification.Notification{
		ID: "x", CreatedAt: time.Now(), Type: notification.TypeReply,
		NotifierID: "u_a", NoteID: "n_1",
	}

	out, err := currentPacker().PackNotifications([]NotificationItem{{N: n, User: notifier, Note: note}}, idGen, instLookup, nil)
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Len(t, instLookup.calls, 1, "host 重複は uniq 化されて 1 回の fetch")
	assert.ElementsMatch(t, []string{host}, instLookup.calls[0])
}

// #1559 roleAssigned: lookup が role を返せば packed role を embed し roleId は出さない。
func TestPackNotification_RoleAssigned_PacksRole(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:        idGen.Generate(time.Now()),
		CreatedAt: time.Now(),
		Type:      notification.TypeRoleAssigned,
		Extra:     map[string]any{"roleId": "r1"},
	}
	lookup := func(roleID string) (map[string]any, bool, error) {
		assert.Equal(t, "r1", roleID)
		return map[string]any{"id": "r1", "name": "VIP"}, true, nil
	}
	out := currentPacker().PackNotification(n, nil, nil, idGen, nil, nil, WithRoleLookup(lookup))
	require.NotNil(t, out)
	assert.Equal(t, "roleAssigned", out["type"])
	role, ok := out["role"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "VIP", role["name"])
	_, hasRoleID := out["roleId"]
	assert.False(t, hasRoleID, "roleId は packed role に解決済なので surface しない")
}

// role 削除済 (lookup が false) なら通知ごと drop する。
func TestPackNotification_RoleAssigned_DroppedWhenRoleDeleted(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:        idGen.Generate(time.Now()),
		CreatedAt: time.Now(),
		Type:      notification.TypeRoleAssigned,
		Extra:     map[string]any{"roleId": "gone"},
	}
	lookup := func(string) (map[string]any, bool, error) { return nil, false, nil }
	assert.Nil(t, currentPacker().PackNotification(n, nil, nil, idGen, nil, nil, WithRoleLookup(lookup)))
}

// #4263: 1 ページの中では、同じロールの lookup を 1 回にまとめる。lookup はロールの
// 取得と人数を数える文を流すので、通知ごとに呼ぶと同じ問い合わせが件数分走る。
// 削除済み (false、エラーなし) は覚えて、そのロールの通知はどれも落とす。
// 人数の失敗 (ok で 0 人) は覚えず、次の通知で引き直し、その通知は出す。
func TestPackNotifications_RoleAssigned_LooksUpEachRoleOnce(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	var items []NotificationItem
	for _, roleID := range []string{"r1", "gone", "r1", "r2", "gone", "countfail", "r1", "countfail"} {
		items = append(items, NotificationItem{N: &notification.Notification{
			ID:        idGen.Generate(time.Now()),
			CreatedAt: time.Now(),
			Type:      notification.TypeRoleAssigned,
			Extra:     map[string]any{"roleId": roleID},
		}})
	}
	calls := map[string]int{}
	lookup := func(roleID string) (map[string]any, bool, error) {
		calls[roleID]++
		switch roleID {
		case "gone":
			return nil, false, nil
		case "countfail":
			return map[string]any{"id": roleID, "usersCount": 0}, true, errors.New("count failed")
		}
		return map[string]any{"id": roleID}, true, nil
	}
	out, err := currentPacker().PackNotifications(items, idGen, nil, nil, WithRoleLookup(lookup))
	require.NoError(t, err)
	got := make([]any, 0, len(out))
	for _, o := range out {
		got = append(got, o["role"].(map[string]any)["id"])
	}
	assert.Equal(t, []any{"r1", "r1", "r2", "countfail", "r1", "countfail"}, got,
		"削除済みのロールの通知だけを落とし、順序を保つ")
	assert.Equal(t, map[string]int{"r1": 1, "gone": 1, "r2": 1, "countfail": 2}, calls,
		"成功と削除済みは 1 回、失敗は通知ごとに引き直す")

	// 別のページ (別の呼び出し) では引き直す。覚えるのは 1 回の呼び出しの中だけ。
	_, err = currentPacker().PackNotifications(items[:1], idGen, nil, nil, WithRoleLookup(lookup))
	require.NoError(t, err)
	assert.Equal(t, 2, calls["r1"])
}

// #4263: 失敗は引き直すが、記録はロールごとに 1 回だけにする。引き直すたびに記録すると、
// 1 ページ (最大 100 件) の同じロールの通知の数だけログが出る。取得の失敗は
// PackNotifications がエラーで返すので、ここでは記録しない (#4681)。
func TestMemoizeRoleLookup_WarnsOncePerRole(t *testing.T) {
	calls := map[string]int{}
	lookup := func(roleID string) (map[string]any, bool, error) {
		calls[roleID]++
		if roleID == "countfail" {
			return map[string]any{"id": roleID, "usersCount": 0}, true, errors.New("count failed")
		}
		return nil, false, errors.New("role fetch failed")
	}
	warned := map[string]int{}
	memo := memoizeRoleLookup(lookup, func(roleID string, err error) {
		require.Error(t, err)
		warned[roleID]++
	})
	for _, roleID := range []string{"fetchfail", "fetchfail", "countfail", "fetchfail", "countfail", "countfail"} {
		_, _, err := memo(roleID)
		assert.Error(t, err, "失敗は呼び出し元にも返す")
	}
	assert.Equal(t, map[string]int{"fetchfail": 3, "countfail": 3}, calls, "失敗は覚えずに引き直す")
	assert.Equal(t, map[string]int{"countfail": 1}, warned, "記録はロールごとに 1 回")
}

// #4263: 本番の経路 (PackNotifications が渡す warnRolePartial) で、人数の失敗が
// ロールごとに 1 行だけ記録される。slog の既定はプロセス全体の状態なので、張り替えて
// t.Cleanup で戻す (t.Parallel は使わない)。
func TestPackNotifications_RoleAssigned_WarnsOncePerFailingRole(t *testing.T) {
	var logs lockedLogBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	idGen, _ := id.NewGenerator("aidx")
	var items []NotificationItem
	for _, roleID := range []string{"r1", "countfail", "countfail", "r1"} {
		items = append(items, NotificationItem{N: &notification.Notification{
			ID:        idGen.Generate(time.Now()),
			CreatedAt: time.Now(),
			Type:      notification.TypeRoleAssigned,
			Extra:     map[string]any{"roleId": roleID},
		}})
	}
	lookup := func(roleID string) (map[string]any, bool, error) {
		if roleID == "countfail" {
			return map[string]any{"id": roleID, "usersCount": 0}, true, errors.New("count failed")
		}
		return map[string]any{"id": roleID}, true, nil
	}
	out, err := currentPacker().PackNotifications(items, idGen, nil, nil, WithRoleLookup(lookup))
	require.NoError(t, err)
	assert.Len(t, out, 4)

	output := logs.String()
	assert.Equalf(t, 1, strings.Count(output, "level=WARN"), "logs:\n%s", output)
	assert.Containsf(t, output, "roleId=countfail", "logs:\n%s", output)
}

// #4681: 埋め込む中身を読めなかったら、その通知を落とさずに全体を失敗させる。落として
// 返すと、一覧を返した後の既読化で、見せていない通知まで既読になる。1 件だけを包む
// PackNotification は、エラーを返す先が無いので、記録して落とす。
func TestPackNotifications_FailsWhenContentsCannotBeRead(t *testing.T) {
	boom := errors.New("connection refused")
	idGen, _ := id.NewGenerator("aidx")
	for _, tt := range []struct {
		typ notification.Type
		opt NotificationOption
	}{
		{notification.TypeRoleAssigned, WithRoleLookup(func(string) (map[string]any, bool, error) { return nil, false, boom })},
		{notification.TypeChatRoomInvitationReceived, WithChatInvitationLookup(func(string, string) (map[string]any, bool, error) { return nil, false, boom })},
		{notification.TypeEmojiApplicationProcessed, WithEmojiApplicationLookup(func(string) (EmojiApplicationStatus, bool, error) { return EmojiApplicationStatus{}, false, boom })},
		{notification.TypeEmojiApplicationReceived, WithEmojiApplicationLookup(func(string) (EmojiApplicationStatus, bool, error) { return EmojiApplicationStatus{}, false, boom })},
		{notification.TypeSignupApplicationReceived, WithSignupApplicationLookup(func(string) (SignupApplicationStatus, bool, error) { return SignupApplicationStatus{}, false, boom })},
	} {
		t.Run(string(tt.typ), func(t *testing.T) {
			var logs lockedLogBuffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			n := &notification.Notification{ID: "n1", CreatedAt: time.Now(), Type: tt.typ}
			items := []NotificationItem{{N: &notification.Notification{ID: "n0", Type: notification.TypeTest}}, {N: n}}
			out, err := currentPacker().PackNotifications(items, idGen, nil, nil, tt.opt)
			require.ErrorIs(t, err, boom)
			assert.ErrorContains(t, err, string(tt.typ))
			assert.Nil(t, out)

			assert.Empty(t, logs.String(), "返したエラーは呼び出し元が記録する")
			assert.Nil(t, currentPacker().PackNotification(n, nil, nil, idGen, nil, nil, tt.opt))
			assert.Contains(t, logs.String(), "notificationId=n1")
		})
	}
}

// lockedLogBuffer is a bytes.Buffer safe to share with a slog handler.
type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// role lookup 未配線でも安全側に倒して通知を drop する。
func TestPackNotification_RoleAssigned_DroppedWhenLookupUnset(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:        idGen.Generate(time.Now()),
		CreatedAt: time.Now(),
		Type:      notification.TypeRoleAssigned,
		Extra:     map[string]any{"roleId": "r1"},
	}
	assert.Nil(t, currentPacker().PackNotification(n, nil, nil, idGen, nil, nil))
}

// #1559 chatRoomInvitationReceived: lookup が invitation を返せば packed
// invitation を embed し invitationId は出さない。
func TestPackNotification_ChatRoomInvitation_PacksInvitation(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:         idGen.Generate(time.Now()),
		CreatedAt:  time.Now(),
		Type:       notification.TypeChatRoomInvitationReceived,
		NotifierID: "u_inviter",
		Extra:      map[string]any{"invitationId": "inv1"},
	}
	inviter := &model.User{ID: "u_inviter", Username: "inviter"}
	lookup := func(invID, viewerID string) (map[string]any, bool, error) {
		assert.Equal(t, "inv1", invID)
		assert.Equal(t, "u_me", viewerID)
		return map[string]any{"id": invID, "roomId": "room1"}, true, nil
	}
	out := currentPacker().PackNotification(n, inviter, nil, idGen, nil, nil, WithChatInvitationLookup(lookup), WithViewer("u_me"))
	require.NotNil(t, out)
	assert.Equal(t, "chatRoomInvitationReceived", out["type"])
	assert.Equal(t, "u_inviter", out["userId"], "notifier(招待者) は userId として出る")
	inv, ok := out["invitation"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "room1", inv["roomId"])
	_, hasInvID := out["invitationId"]
	assert.False(t, hasInvID, "invitationId は packed invitation に解決済なので surface しない")
}

// invitation 削除済 (lookup が false) なら通知ごと drop する。
func TestPackNotification_ChatRoomInvitation_DroppedWhenDeleted(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:        idGen.Generate(time.Now()),
		CreatedAt: time.Now(),
		Type:      notification.TypeChatRoomInvitationReceived,
		Extra:     map[string]any{"invitationId": "gone"},
	}
	lookup := func(string, string) (map[string]any, bool, error) { return nil, false, nil }
	assert.Nil(t, currentPacker().PackNotification(n, nil, nil, idGen, nil, nil, WithChatInvitationLookup(lookup)))
}

// lookup 未配線でも安全側に倒して通知を drop する。
func TestPackNotification_ChatRoomInvitation_DroppedWhenLookupUnset(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID:        idGen.Generate(time.Now()),
		CreatedAt: time.Now(),
		Type:      notification.TypeChatRoomInvitationReceived,
		Extra:     map[string]any{"invitationId": "inv1"},
	}
	assert.Nil(t, currentPacker().PackNotification(n, nil, nil, idGen, nil, nil))
}

// #2735: 通知の note embed に files が入ること。packNoteAtDepth は Files を空
// スライスで初期化するだけなので、resolver を渡さない限り添付メディアは返らない。
func TestPackNotification_ResolvesNoteFiles(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	files := &stubDriveFileLookup{files: map[string]*model.DriveFile{
		"f1": {ID: "f1", Name: "a.png", Type: "image/png", URL: "https://example.com/f1"},
	}}
	r := NewNoteFieldResolver(currentPacker(), files, nil, nil, idGen)

	n := &notification.Notification{
		ID: idGen.Generate(time.Now()), CreatedAt: time.Now(),
		Type: notification.TypeMention, NotifierID: "u_bob", NoteID: "n1",
	}
	note := &model.Note{ID: "n1", UserID: "u_bob", FileIDs: model.StringArray{"f1"}}

	out := currentPacker().PackNotification(n, nil, note, idGen, nil, nil, WithNoteFieldResolver(r))
	packed, ok := out["note"].(NoteEntity)
	require.True(t, ok)
	require.Len(t, packed.Files, 1)
}

// resolver 未配線 (nil) でも panic せず、従来どおり files が空配列で返ること。
// pin しているのは外形的な契約で、guard は resolveNoteFields と
// NoteFieldResolver.Apply の nil receiver の 2 段どちらでも成立する。
func TestPackNotification_NilNoteFieldResolverIsNoOp(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	n := &notification.Notification{
		ID: idGen.Generate(time.Now()), CreatedAt: time.Now(),
		Type: notification.TypeMention, NotifierID: "u_bob", NoteID: "n1",
	}
	note := &model.Note{ID: "n1", UserID: "u_bob", FileIDs: model.StringArray{"f1"}}

	out := currentPacker().PackNotification(n, nil, note, idGen, nil, nil, WithNoteFieldResolver(nil))
	packed, ok := out["note"].(NoteEntity)
	require.True(t, ok)
	assert.Empty(t, packed.Files)
}

// ページ全体を 1 バッチで解決すること。1 通知ごとに Apply を呼ぶと drive_file
// lookup が件数分に増えるので、既存の Instance / Emoji resolver と同じく
// lookup 呼び出しは 1 回に畳む。
func TestPackNotifications_BatchesNoteFileLookup(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	files := &stubDriveFileLookup{files: map[string]*model.DriveFile{
		"f1": {ID: "f1", Name: "a.png", Type: "image/png", URL: "https://example.com/f1"},
		"f2": {ID: "f2", Name: "b.png", Type: "image/png", URL: "https://example.com/f2"},
	}}
	r := NewNoteFieldResolver(currentPacker(), files, nil, nil, idGen)

	items := make([]NotificationItem, 0, 2)
	for i, spec := range []struct{ noteID, fileID string }{{"n1", "f1"}, {"n2", "f2"}} {
		items = append(items, NotificationItem{
			N: &notification.Notification{
				ID: idGen.Generate(time.Now().Add(time.Duration(i) * time.Second)), CreatedAt: time.Now(),
				Type: notification.TypeMention, NotifierID: "u_bob", NoteID: spec.noteID,
			},
			Note: &model.Note{ID: spec.noteID, UserID: "u_bob", FileIDs: model.StringArray{spec.fileID}},
		})
	}

	out, err := currentPacker().PackNotifications(items, idGen, nil, nil, WithNoteFieldResolver(r))
	require.NoError(t, err)
	require.Len(t, out, 2)
	// **どの通知行にどの note が戻ったか**まで見る。resolveNoteFields は値型 slice に
	// 抜き出して書き戻すので、対応付けを取り違えると通知 A の行に通知 B の note が
	// 載る。件数だけ見ると (どちらも 1 件なので) 取りこぼす。
	for i, want := range []string{"f1", "f2"} {
		packed, ok := out[i]["note"].(NoteEntity)
		require.True(t, ok)
		require.Len(t, packed.Files, 1)
		df, ok := packed.Files[0].(DriveFileEntity)
		require.True(t, ok)
		assert.Equal(t, want, df.ID, "out[%d] には対応する note が戻ること", i)
	}
	assert.Equal(t, 1, files.calls)
}

// note を持つ通知と持たない通知が混ざったページで、note が正しい行に戻ること。
// resolveNoteFields は note を持つ行だけを抜き出して idx で戻すので、その間接参照を
// 落とすと follow 通知の行に mention の note が生え、mention 側は未解決のままになる
// (全件 note ありのバッチだけを見ていると取りこぼす失敗モード)。
func TestPackNotifications_MixedNoteAndNoteLessRows(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	files := &stubDriveFileLookup{files: map[string]*model.DriveFile{
		"f1": {ID: "f1", Name: "a.png", Type: "image/png", URL: "https://example.com/f1"},
	}}
	r := NewNoteFieldResolver(currentPacker(), files, nil, nil, idGen)

	base := time.Now()
	items := []NotificationItem{
		{N: &notification.Notification{
			ID: idGen.Generate(base), CreatedAt: base,
			Type: notification.TypeFollow, NotifierID: "u_bob",
		}},
		{
			N: &notification.Notification{
				ID: idGen.Generate(base.Add(time.Second)), CreatedAt: base,
				Type: notification.TypeMention, NotifierID: "u_bob", NoteID: "n1",
			},
			Note: &model.Note{ID: "n1", UserID: "u_bob", FileIDs: model.StringArray{"f1"}},
		},
	}

	out, err := currentPacker().PackNotifications(items, idGen, nil, nil, WithNoteFieldResolver(r))
	require.NoError(t, err)
	require.Len(t, out, 2)
	_, hasNote := out[0]["note"]
	assert.False(t, hasNote, "note を持たない通知の行に note が生えないこと")
	packed, ok := out[1]["note"].(NoteEntity)
	require.True(t, ok)
	require.Len(t, packed.Files, 1, "note を持つ側の files が解決されること")
}

// note を伴わない通知 (follow 等) しかない場合は drive_file lookup を呼ばない。
// pin しているのは外形的な契約で、guard は resolveNoteFields の `len(notes) == 0` と
// ResolveFiles の `len(allIDs) == 0` の 2 段どちらでも成立する。
func TestPackNotifications_NoNoteSkipsFileLookup(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	files := &stubDriveFileLookup{files: map[string]*model.DriveFile{}}
	r := NewNoteFieldResolver(currentPacker(), files, nil, nil, idGen)

	out, err := currentPacker().PackNotifications([]NotificationItem{{
		N: &notification.Notification{
			ID: idGen.Generate(time.Now()), CreatedAt: time.Now(),
			Type: notification.TypeFollow, NotifierID: "u_bob",
		},
	}}, idGen, nil, nil, WithNoteFieldResolver(r))
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, 0, files.calls)
}

// #2735: viewer 依存 field も notifiee 視点で解決されること。viewer は
// WithViewer で渡した notifiee ID から組み立てる。
func TestPackNotification_ResolvesViewerFieldsForNotifiee(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	reactions := &stubNoteReactionLookup{rows: map[string]*model.NoteReaction{
		"n1": {NoteID: "n1", Reaction: "👍"},
	}}
	r := NewNoteFieldResolver(currentPacker(), nil, reactions, nil, idGen)

	n := &notification.Notification{
		ID: idGen.Generate(time.Now()), CreatedAt: time.Now(),
		Type: notification.TypeReaction, NotifierID: "u_bob", NoteID: "n1", Reaction: "👍",
	}
	note := &model.Note{
		ID: "n1", UserID: "u_alice",
		Reactions: datatypes.JSON([]byte(`{"👍":1}`)),
	}

	out := currentPacker().PackNotification(n, nil, note, idGen, nil, nil,
		WithViewer("u_alice"), WithNoteFieldResolver(r))
	packed, ok := out["note"].(NoteEntity)
	require.True(t, ok)
	require.NotNil(t, packed.MyReaction)
	assert.Equal(t, "👍", *packed.MyReaction)
}

// WithViewer が空 (= notifiee 不明) なら viewer 依存 field は解決しない。
// 空 ID で note_reaction を引きに行かないことの guard。
func TestPackNotification_EmptyViewerSkipsViewerFields(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	reactions := &countingReactionLookup{rows: map[string]*model.NoteReaction{
		"n1": {NoteID: "n1", Reaction: "👍"},
	}}
	r := NewNoteFieldResolver(currentPacker(), nil, reactions, nil, idGen)

	n := &notification.Notification{
		ID: idGen.Generate(time.Now()), CreatedAt: time.Now(),
		Type: notification.TypeReaction, NoteID: "n1",
	}
	note := &model.Note{ID: "n1", UserID: "u_alice", Reactions: datatypes.JSON([]byte(`{"👍":1}`))}

	out := currentPacker().PackNotification(n, nil, note, idGen, nil, nil, WithNoteFieldResolver(r))
	packed, ok := out["note"].(NoteEntity)
	require.True(t, ok)
	assert.Nil(t, packed.MyReaction)
	assert.Empty(t, reactions.queriedID, "viewer 不明のまま note_reaction を引かないこと")
}
