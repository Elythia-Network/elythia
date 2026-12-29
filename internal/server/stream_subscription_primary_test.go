package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"

	corechat "github.com/elythia-network/elythia/internal/core/chat"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/stream"
	"github.com/elythia-network/elythia/internal/stream/channels"
	"github.com/elythia-network/elythia/internal/testutil"
)

// openWithEmptyReplica opens the test database with a read replica that has
// the given tables but none of their rows yet.
//
// レプリカの遅れは、同じ DB の中の空の schema で模す (repository の
// note_primary_test.go と同じ形)。
func openWithEmptyReplica(t *testing.T, db *gorm.DB, replicaSchema string, tables ...string) *gorm.DB {
	t.Helper()
	var primarySchema string
	require.NoError(t, db.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	require.NoError(t, db.Exec("DROP SCHEMA IF EXISTS "+replicaSchema+" CASCADE").Error)
	require.NoError(t, db.Exec("CREATE SCHEMA "+replicaSchema).Error)
	t.Cleanup(func() { db.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	for _, table := range tables {
		require.NoError(t, db.Exec(fmt.Sprintf(
			`CREATE TABLE %s."%s" (LIKE "%s"."%s" INCLUDING ALL)`, replicaSchema, table, primarySchema, table)).Error)
	}
	open := func(schema string) gorm.Dialector {
		return postgres.New(postgres.Config{DSN: testutil.TestDSNForSchema(schema), PreferSimpleProtocol: true})
	}
	gdb, err := gorm.Open(open(primarySchema), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, gdb.Use(dbresolver.Register(dbresolver.Config{Replicas: []gorm.Dialector{open(replicaSchema)}})))
	return gdb
}

// A subscription the server refuses is not reported to the client, which does
// not ask again. The checks must therefore not take a row a lagging replica
// has not received for a missing one (#4648).
func TestStreamSubscriptions_AcceptRowsTheReplicaHasNotReceived(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	gdb := openWithEmptyReplica(t, db, "server_stream_subscription_replica",
		"user", "user_list", "user_list_membership", "antenna", "clip", "chat_room", "chat_room_membership")

	const viewer, other, stranger = "ssp_viewer", "ssp_other", "ssp_stranger"
	clean := func() { db.Exec(`DELETE FROM "user" WHERE id IN ?`, []string{viewer, other, stranger}) }
	clean()
	t.Cleanup(clean)
	for _, row := range []any{
		&model.User{ID: viewer, Username: viewer, UsernameLower: viewer},
		&model.User{ID: other, Username: other, UsernameLower: other},
		&model.User{ID: stranger, Username: stranger, UsernameLower: stranger},
		&model.UserList{ID: "ssp_list", UserID: viewer, Name: "l"},
		&model.UserListMembership{ID: "ssp_lm", UserListID: "ssp_list", UserID: other, WithReplies: true},
		&model.Antenna{ID: "ssp_antenna", LastUsedAt: time.Now(), UserID: viewer, Name: "a", Src: "all"},
		&model.Clip{ID: "ssp_clip", UserID: viewer, Name: "c"},
		&model.ChatRoom{ID: "ssp_room", Name: "r", OwnerID: other},
		&model.ChatRoomMembership{ID: "ssp_rm", UserID: viewer, RoomID: "ssp_room"},
	} {
		require.NoError(t, db.Create(row).Error)
	}
	// 前提: 普通の repository の読み取りはレプリカへ行き、まだ届いていない。
	_, err = repository.NewUserListRepository(gdb).FindByID("ssp_list")
	require.True(t, repository.IsNotFound(err))

	repos := newStreamSubscriptionRepos(gdb)
	chat := corechat.NewService(repository.NewChatRepository(gdb), nil, nil, nil, nil)
	chat.SetRoomAccessRepo(repos.chat)
	d := allStreamChannelDeps()
	d.antennas, d.clips, d.userLists = repos.antennas, repos.clips, repos.userLists
	d.chat, d.chatRoom = chat, channels.NewChatRoomFactory(chat)
	factories := map[string]stream.ChannelFactory{}
	for _, c := range builtinStreamChannels(d) {
		factories[c.name] = c.factory
	}

	for name, params := range map[string]string{
		"userList": `{"listId":"ssp_list"}`,
		"antenna":  `{"antennaId":"ssp_antenna"}`,
		"clip":     `{"clipId":"ssp_clip"}`,
		"chatRoom": `{"roomId":"ssp_room"}`,
	} {
		t.Run(name, func(t *testing.T) {
			owner := &antennaTestContext{user: &model.User{ID: viewer}}
			assert.NoError(t, factories[name](owner).Init(json.RawMessage(params)))
			denied := &antennaTestContext{user: &model.User{ID: stranger}}
			assert.Error(t, factories[name](denied).Init(json.RawMessage(params)), "someone else must still be refused")
		})
	}

	t.Run("userList keeps the current withReplies", func(t *testing.T) {
		ctx := &antennaTestContext{user: &model.User{ID: viewer}}
		ch := factories["userList"](ctx)
		require.NoError(t, ch.Init(json.RawMessage(`{"listId":"ssp_list"}`)))
		ch.OnRedisEvent([]byte(`{"id":"n","userId":"` + other + `","visibility":"public","replyId":"r","reply":{"id":"r","userId":"` + stranger + `","visibility":"public"}}`))
		assert.Len(t, ctx.sent, 1, "a reply of a member with withReplies must be delivered")
	})
}

// subNote reads the replica first and asks the primary only when the replica
// does not show the note; the check of an existing subscription always asks
// the primary (#4648).
func TestStreamNoteVisibility(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	const replica = "server_stream_note_replica"
	gdb := openWithEmptyReplica(t, db, replica, "user", "note", "following")

	const viewer, author, stranger = "snv_viewer", "snv_author", "snv_stranger"
	clean := func() { db.Exec(`DELETE FROM "user" WHERE id IN ?`, []string{viewer, author, stranger}) }
	clean()
	t.Cleanup(clean)
	for _, row := range []any{
		&model.User{ID: viewer, Username: viewer, UsernameLower: viewer},
		&model.User{ID: author, Username: author, UsernameLower: author},
		&model.User{ID: stranger, Username: stranger, UsernameLower: stranger},
		&model.Note{ID: "snv_note", UserID: author, Visibility: model.NoteVisibilityFollowers},
		&model.Following{ID: "snv_f", FollowerID: viewer, FolloweeID: author},
	} {
		require.NoError(t, db.Create(row).Error)
	}
	read := corenote.NewQueryService(repository.NewNoteRepository(gdb), repository.NewFollowingRepository(gdb))
	repos := newStreamSubscriptionRepos(gdb)
	v := newStreamNoteVisibility(read, repos, true)
	me, them := &model.User{ID: viewer}, &model.User{ID: stranger}

	_, err = read.RequireVisible(me, "snv_note")
	require.ErrorIs(t, err, corenote.ErrNoteNotFound, "the replica has not received the note")

	n, err := v.RequireVisible(me, "snv_note")
	require.NoError(t, err)
	assert.Equal(t, author, n.UserID)
	assert.NoError(t, v.RecheckVisible(me, "snv_note"))
	_, err = v.RequireVisible(them, "snv_note")
	assert.ErrorIs(t, err, corenote.ErrNoteNotFound)
	assert.ErrorIs(t, v.RecheckVisible(them, "snv_note"), corenote.ErrNoteNotFound)

	// レプリカにだけ残っている (主の DB では消えた) 投稿。購読はレプリカの答えで済ませ、
	// 購読した後の見直しは主の DB に従う。
	require.NoError(t, db.Exec(`INSERT INTO `+replica+`."user" SELECT * FROM "user" WHERE id = ?`, author).Error)
	require.NoError(t, db.Exec(`INSERT INTO `+replica+`."note" SELECT * FROM "note" WHERE id = 'snv_note'`).Error)
	require.NoError(t, db.Exec(`UPDATE `+replica+`."note" SET visibility = 'public'`).Error)
	require.NoError(t, db.Exec(`DELETE FROM "note" WHERE id = 'snv_note'`).Error)
	_, err = v.RequireVisible(me, "snv_note")
	assert.NoError(t, err, "a note the replica shows does not cost a read of the primary")
	assert.ErrorIs(t, v.RecheckVisible(me, "snv_note"), corenote.ErrNoteNotFound)

	// 消えた投稿は渡された内容で判定し、フォローは主の DB で見る (#4653)。
	deleted := &model.Note{ID: "snv_note", UserID: author, Visibility: model.NoteVisibilityFollowers}
	assert.NoError(t, v.RecheckDeleted(me, deleted), "the replica has not received the follow")
	assert.ErrorIs(t, v.RecheckDeleted(them, deleted), corenote.ErrNoteNotFound)
}

// Without replicas the refusal is final: the same database would answer the
// same. A failure to read is passed on, not retried.
func TestStreamNoteVisibility_AsksThePrimaryOnlyWhenItCanDiffer(t *testing.T) {
	empty, full := testutil.NewMockNoteRepository(), testutil.NewMockNoteRepository()
	full.Notes["n"] = &model.Note{ID: "n", UserID: "a", Visibility: model.NoteVisibilityPublic}
	repos := streamSubscriptionRepos{notes: full}

	_, err := newStreamNoteVisibility(corenote.NewQueryService(empty, nil), repos, false).RequireVisible(nil, "n")
	assert.ErrorIs(t, err, corenote.ErrNoteNotFound)
	_, err = newStreamNoteVisibility(corenote.NewQueryService(empty, nil), repos, true).RequireVisible(nil, "n")
	assert.NoError(t, err)

	down := errors.New("replica down")
	_, err = newStreamNoteVisibility(corenote.NewQueryService(failingNoteRepo{empty, down}, nil), repos, true).RequireVisible(nil, "n")
	assert.ErrorIs(t, err, down)
}

type failingNoteRepo struct {
	repository.NoteRepository
	err error
}

func (r failingNoteRepo) FindByIDWithUser(string) (*model.Note, error) { return nil, r.err }
