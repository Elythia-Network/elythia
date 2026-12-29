package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/stream"
	"github.com/elythia-network/elythia/internal/testutil"
)

// memoryPubSub delivers what is published to the subscribers synchronously.
type memoryPubSub struct {
	mu       sync.Mutex
	next     int
	handlers map[string]map[int]func([]byte)
}

func (b *memoryPubSub) Subscribe(topic string, handler func([]byte)) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	id := b.next
	if b.handlers[topic] == nil {
		b.handlers[topic] = map[int]func([]byte){}
	}
	b.handlers[topic][id] = handler
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.handlers[topic], id)
	}
}

func (b *memoryPubSub) Publish(_ context.Context, topic string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	b.mu.Lock()
	handlers := make([]func([]byte), 0, len(b.handlers[topic]))
	for _, h := range b.handlers[topic] {
		handlers = append(handlers, h)
	}
	b.mu.Unlock()
	for _, h := range handlers {
		h(raw)
	}
	return nil
}

// recordingConn is a stream.Conn that keeps every frame written to it.
type recordingConn struct {
	mu     sync.Mutex
	frames []string
	closed chan struct{}
	once   sync.Once
}

func (c *recordingConn) ReadMessage() (int, []byte, error) {
	<-c.closed
	return 0, nil, errors.New("closed")
}

func (c *recordingConn) WriteMessage(_ int, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, string(data))
	return nil
}
func (c *recordingConn) WriteControl(int, []byte, time.Time) error { return nil }
func (c *recordingConn) SetReadDeadline(time.Time) error           { return nil }
func (c *recordingConn) SetWriteDeadline(time.Time) error          { return nil }
func (c *recordingConn) SetReadLimit(int64)                        {}
func (c *recordingConn) SetPongHandler(func(string) error)         {}
func (c *recordingConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *recordingConn) written() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.frames)
}

// The `deleted` event is published after the row is gone, so it must reach
// everyone who could see a followers-only note without reading the note again
// (#4653).
func TestStream_DeletedFollowersNoteReachesEveryoneWhoCouldSeeIt(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)

	const author, follower, former, mentioned, replied = "snd_author", "snd_follower", "snd_former", "snd_mentioned", "snd_replied"
	users := []string{author, follower, former, mentioned, replied}
	clean := func() { db.Exec(`DELETE FROM "user" WHERE id IN ?`, users) }
	clean()
	t.Cleanup(clean)
	for _, id := range users {
		require.NoError(t, db.Create(&model.User{ID: id, Username: id, UsernameLower: id}).Error)
	}
	parentID, repliedID := "snd_parent", replied
	for _, row := range []any{
		&model.Following{ID: "snd_f1", FollowerID: follower, FolloweeID: author},
		&model.Following{ID: "snd_f2", FollowerID: former, FolloweeID: author},
		&model.Note{ID: parentID, UserID: replied, Visibility: model.NoteVisibilityPublic},
		&model.Note{ID: "snd_note", UserID: author, Visibility: model.NoteVisibilityFollowers,
			ReplyID: &parentID, ReplyUserID: &repliedID, Mentions: model.StringArray{mentioned}},
	} {
		require.NoError(t, db.Create(row).Error)
	}

	bus := &memoryPubSub{handlers: map[string]map[int]func([]byte){}}
	notes := repository.NewNoteRepository(db)
	visibility := newStreamNoteVisibility(
		corenote.NewQueryService(notes, repository.NewFollowingRepository(db)), newStreamSubscriptionRepos(db), false)
	deletes := corenote.NewDeleteService(notes)
	deletes.SetNoteStreamHook(&noteDeleteStreamAdapter{pub: stream.NewNoteEventPublisher(bus)})

	cases := []struct {
		name   string
		viewer string
		// followees is the connection's followee list when the note is deleted.
		followees map[string]bool
		want      bool
	}{
		{name: "author", viewer: author, want: true},
		{name: "follower", viewer: follower, followees: map[string]bool{author: false}, want: true},
		{name: "follower missing from the followee list", viewer: follower, want: true},
		{name: "mentioned", viewer: mentioned, want: true},
		{name: "reply target", viewer: replied, want: true},
		{name: "unfollowed since", viewer: former, want: false},
	}
	conns := make([]*stream.Connection, len(cases))
	recorded := make([]*recordingConn, len(cases))
	for i, tc := range cases {
		recorded[i] = &recordingConn{closed: make(chan struct{})}
		conns[i] = stream.NewConnection(tc.name, &model.User{ID: tc.viewer}, recorded[i])
		go conns[i].Start()
		t.Cleanup(conns[i].Close)
		conns[i].SetFollowingSnapshot(tc.followees)
		d := stream.NewDispatcher(conns[i], nil, bus)
		d.SetNoteVisibilityChecker(visibility)
		d.HandleClientMessage("subNote", json.RawMessage(`{"id":"snd_note"}`))
	}
	require.Len(t, bus.handlers["noteStream:snd_note"], len(cases), "every viewer can see the note when subscribing")

	require.NoError(t, db.Exec(`DELETE FROM "following" WHERE id = 'snd_f2'`).Error)
	require.NoError(t, deletes.Delete(&model.User{ID: author}, "snd_note"))

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 送信は順に行われるので、目印が書かれた時点で、その前の分は出揃っている。
			require.NoError(t, conns[i].Send("end"))
			require.Eventually(t, func() bool { return slices.Contains(recorded[i].written(), `"end"`) }, 5*time.Second, 5*time.Millisecond)
			frames := recorded[i].written()
			if !tc.want {
				assert.Equal(t, []string{`"end"`}, frames)
				return
			}
			require.Len(t, frames, 2)
			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(frames[0]), &got))
			body, _ := got["body"].(map[string]any)
			inner, _ := body["body"].(map[string]any)
			assert.NotEmpty(t, inner["deletedAt"])
			// 判定に使った項目 (メンション先など) は、クライアントへ送らない。
			assert.Equal(t, map[string]any{
				"type": "noteUpdated",
				"body": map[string]any{
					"id":   "snd_note",
					"type": "deleted",
					"body": map[string]any{"deletedAt": inner["deletedAt"]},
				},
			}, got)
		})
	}
}
