package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/config"
	corenotification "github.com/elythia-network/elythia/internal/core/notification"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A notification whose contents, or the privilege to see it, could not be read
// is not a deleted one (#4681): the list fails and nothing is marked as read.
// One whose contents are really gone is still dropped with a 200.
func TestNotificationLists_LookupDBFailureIs500(t *testing.T) {
	db, reads := openFailingDB(t)
	type body = map[string]any
	const gone = "a000000000468199"
	cases := []struct {
		typ      corenotification.Type
		key, ref string
		table    string
	}{
		{corenotification.TypeRoleAssigned, "roleId", "nl_role", "role"},
		{corenotification.TypeChatRoomInvitationReceived, "invitationId", "nl_inv", "chat_room_invitation"},
		{corenotification.TypeChatRoomInvitationReceived, "invitationId", "nl_inv", "chat_room"},
		{corenotification.TypeEmojiApplicationProcessed, "applicationId", "nl_emoji", "emoji_application"},
		{corenotification.TypeEmojiApplicationReceived, "applicationId", "nl_emoji", "emoji_application"},
		{corenotification.TypeSignupApplicationReceived, "applicationId", "nl_signup", "signup_application"},
		// 受け手の権限。ロールは短い間キャッシュされるので、利用者は項目ごとに分ける。
		{corenotification.TypeEmojiApplicationReceived, "applicationId", "nl_emoji", "role_assignment"},
		{corenotification.TypeSignupApplicationReceived, "applicationId", "nl_signup", "role_assignment"},
	}
	paths := []string{"i/notifications", "i/notifications-grouped"}

	names := []string{"nl_ow"}
	for i := range len(cases) * len(paths) {
		names = append(names, fmt.Sprintf("nl_%02d", i))
	}
	cleanupPluginAccountUsers(t, db, names...)
	srv := newServerWithDB(t, db, func(*config.Config) {})
	for _, name := range names {
		createLocalUser(t, db, name, name, "nltoken4681"+name, "p", false)
	}
	create := func(v any) {
		t.Helper()
		// ID は固定なので、途中で止まった前の実行の残りを先に消す。
		require.NoError(t, db.Delete(v).Error)
		require.NoError(t, db.Create(v).Error)
		t.Cleanup(func() { assert.NoError(t, db.Delete(v).Error) })
	}
	now := time.Now()
	create(&model.Role{ID: "nl_role", Name: "R", IsPublic: true, Target: model.RoleTargetManual, UpdatedAt: now, LastUsedAt: now, CondFormula: []byte("{}"), Policies: []byte("{}")})
	create(&model.Role{ID: "nl_admin", Name: "A", IsAdministrator: true, Target: model.RoleTargetManual, UpdatedAt: now, LastUsedAt: now, CondFormula: []byte("{}"), Policies: []byte("{}")})
	create(&model.EmojiApplication{ID: "nl_emoji", UserID: "nl_ow", Kind: "own", Status: "approved", Name: "e", Aliases: model.StringArray{}})
	create(&model.SignupApplication{ID: "nl_signup", ClaimCodeHash: "nl4681", Status: "pending", Answers: []byte("[]"), CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)})
	create(&model.ChatRoom{ID: "nl_room", Name: "room", OwnerID: "nl_ow"})
	create(&model.ChatRoomInvitation{ID: "nl_inv", UserID: "nl_ow", RoomID: "nl_room"})

	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	ctx := context.Background()
	svc := corenotification.NewService(srv.redis.Default, idGen, srv.config.Redis.KeyPrefix(), nil)
	for i, tt := range cases {
		for j, path := range paths {
			t.Run(fmt.Sprintf("%s %s without %s", path, tt.typ, tt.table), func(t *testing.T) {
				user := names[1+i*len(paths)+j]
				create(&model.RoleAssignment{ID: "a" + user, UserID: user, RoleID: "nl_admin"})
				notify := func(ref string) {
					t.Helper()
					_, err := svc.Create(ctx, corenotification.CreateInput{NotifieeID: user, Type: tt.typ, Extra: body{tt.key: ref}})
					require.NoError(t, err)
				}
				unread := func() int64 {
					t.Helper()
					n, err := svc.UnreadCount(ctx, user)
					require.NoError(t, err)
					return n
				}
				notify(tt.ref)
				notify(gone)

				reads.fail(tt.table)
				t.Cleanup(reads.stop)
				failed := postJSON(t, srv, "/api/"+path, "nltoken4681"+user, body{})
				reads.stop()
				require.Positive(t, reads.hits.Load(), "no read of %s failed", tt.table)
				assert.Equal(t, http.StatusInternalServerError, failed.Code, failed.Body.String())
				assert.Contains(t, failed.Body.String(), "INTERNAL_ERROR")
				assert.EqualValues(t, 2, unread())

				ok := postJSON(t, srv, "/api/"+path, "nltoken4681"+user, body{})
				require.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
				var list []struct{ Type string }
				require.NoError(t, json.Unmarshal(ok.Body.Bytes(), &list))
				require.Len(t, list, 1, "中身が消えた通知だけを落とす")
				assert.Equal(t, string(tt.typ), list[0].Type)
				assert.Zero(t, unread())
			})
		}
	}
}
