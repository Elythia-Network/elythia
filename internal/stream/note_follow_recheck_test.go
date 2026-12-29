package stream

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// switchableNoteVisibility returns a fixed note and lets the test flip
// whether the viewer may still see it.
type switchableNoteVisibility struct {
	mu      sync.Mutex
	note    model.Note
	visible bool
	// err を入れると、見えるかどうかを判定できなかったことにする。
	err error
	// follows は RecheckDeleted でだけ見る、主の DB のフォロー。
	follows bool
	calls   int
	// rechecks は calls のうち RecheckVisible の回数。
	rechecks int
}

func (s *switchableNoteVisibility) RecheckVisible(viewer *model.User, noteID string) error {
	s.mu.Lock()
	s.rechecks++
	s.mu.Unlock()
	_, err := s.RequireVisible(viewer, noteID)
	return err
}

// RecheckDeleted judges by the given note, as if the row were already gone.
func (s *switchableNoteVisibility) RecheckDeleted(viewer *model.User, n *model.Note) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if corenote.CanSeeNoteFunc(viewer, n, func(string, string) bool { return s.follows }) {
		return nil
	}
	if s.err != nil {
		return s.err
	}
	return corenote.ErrNoteNotFound
}

func (s *switchableNoteVisibility) recheckCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rechecks
}

func (s *switchableNoteVisibility) RequireVisible(_ *model.User, noteID string) (*model.Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if !s.visible {
		return nil, corenote.ErrNoteNotFound
	}
	n := s.note
	n.ID = noteID
	return &n, nil
}

func (s *switchableNoteVisibility) set(visible bool) {
	s.mu.Lock()
	s.visible = visible
	s.mu.Unlock()
}

func (s *switchableNoteVisibility) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *switchableNoteVisibility) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

const reactedEvent = `{"type":"reacted","body":{"reaction":":smile:","userId":"u1"}}`

func newRecheckDispatcher(t *testing.T, viewer *model.User, vis *switchableNoteVisibility) (*Dispatcher, *stubBus, *fakeConn, *Connection) {
	t.Helper()
	fc := newFakeConn()
	conn := NewConnection("test", viewer, fc)
	go conn.Start()
	t.Cleanup(conn.Close)
	bus := newStubBus()
	d := NewDispatcher(conn, nil, bus)
	d.SetNoteVisibilityChecker(vis)
	return d, bus, fc, conn
}

func noteSubscribed(d *Dispatcher, bus *stubBus, noteID string) bool {
	bus.mu.Lock()
	_, onBus := bus.subs["noteStream:"+noteID]
	bus.mu.Unlock()
	d.noteSubMu.Lock()
	_, counted := d.noteSubs[noteID]
	d.noteSubMu.Unlock()
	return onBus && counted
}

func TestDispatcher_FollowersNote_FollowerViaSnapshotSkipsDB(t *testing.T) {
	vis := &switchableNoteVisibility{note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}, visible: true}
	d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	conn.SetFollowingSnapshot(map[string]bool{"author": false})

	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
	require.True(t, noteSubscribed(d, bus, "n1"))
	bus.deliver("noteStream:n1", []byte(reactedEvent))

	require.Eventually(t, func() bool { return fc.writeCount() == 1 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, vis.callCount(), "a follower listed in the snapshot must not hit the DB per event")
}

func TestDispatcher_FollowersNote_UnfollowStopsEventsAndDropsSub(t *testing.T) {
	vis := &switchableNoteVisibility{note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}, visible: true}
	d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	conn.SetFollowingSnapshot(map[string]bool{"author": false})
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
	// 2 回 subNote しても (refcount 2)、見えなくなったら購読ごと外す。
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))

	// ブロックやフォロー解除でフォローが外れた。
	conn.UpdateFollowingSnapshot("author", false)
	vis.set(false)
	bus.deliver("noteStream:n1", []byte(reactedEvent))

	time.Sleep(50 * time.Millisecond)
	assert.Zero(t, fc.writeCount(), "events must stop once the viewer no longer follows the author")
	assert.False(t, noteSubscribed(d, bus, "n1"), "the subscription must be dropped")
	d.noteSubMu.Lock()
	_, gated := d.noteFollowGates["n1"]
	d.noteSubMu.Unlock()
	assert.False(t, gated)

	// 外れた後の unsubNote は何もしない。
	d.HandleClientMessage("un", json.RawMessage(`{"id":"n1"}`))
	calls := vis.callCount()
	bus.deliver("noteStream:n1", []byte(reactedEvent))
	assert.Equal(t, calls, vis.callCount(), "a dropped subscription must not keep querying the DB")
}

func TestDispatcher_FollowersNote_NotInSnapshotFallsBackToDB(t *testing.T) {
	// メンションされた非フォロワーや、一覧の上限を超えた分はDBの判定で通す。
	vis := &switchableNoteVisibility{note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}, visible: true}
	d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	conn.SetFollowingSnapshot(map[string]bool{})
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))

	bus.deliver("noteStream:n1", []byte(reactedEvent))
	require.Eventually(t, func() bool { return fc.writeCount() == 1 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 2, vis.callCount())
	assert.Equal(t, 1, vis.recheckCount(), "subscribing asks RequireVisible, an event asks RecheckVisible")
	assert.True(t, noteSubscribed(d, bus, "n1"))
}

// 判定できなかったイベントは送らないが、購読は残し、DBが戻れば届く。
func TestDispatcher_FollowersNote_LookupFailureKeepsSub(t *testing.T) {
	vis := &switchableNoteVisibility{note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}, visible: true}
	d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	conn.SetFollowingSnapshot(map[string]bool{})
	now := time.Now()
	d.now = func() time.Time { return now }
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))

	vis.setErr(errors.New("connection refused"))
	bus.deliver("noteStream:n1", []byte(reactedEvent))
	time.Sleep(50 * time.Millisecond)
	assert.Zero(t, fc.writeCount(), "an event must not be sent while the visibility is unknown")
	require.True(t, noteSubscribed(d, bus, "n1"), "the subscription must survive a transient failure")

	vis.setErr(nil)
	now = now.Add(noteRecheckBackoff)
	bus.deliver("noteStream:n1", []byte(reactedEvent))
	require.Eventually(t, func() bool { return fc.writeCount() == 1 }, time.Second, 5*time.Millisecond)

	// 退会した著者のノートも「見えない」に入る。
	vis.setErr(corenote.ErrNoteAuthorDeleted)
	bus.deliver("noteStream:n1", []byte(reactedEvent))
	assert.False(t, noteSubscribed(d, bus, "n1"))
}

// DBの障害の間、イベントのたびにDBを引いたりログを出したりしない。
func TestDispatcher_FollowersNote_LookupFailureBacksOff(t *testing.T) {
	logs := captureSlog(t)
	vis := &switchableNoteVisibility{note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}, visible: true}
	d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	conn.SetFollowingSnapshot(map[string]bool{})
	now := time.Now()
	d.now = func() time.Time { return now }
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n2"}`))
	vis.setErr(errors.New("connection refused"))
	deliver := func(noteID string) int {
		before := vis.callCount()
		bus.deliver("noteStream:"+noteID, []byte(reactedEvent))
		return vis.callCount() - before
	}
	warns := func() int { return len(logs.records(t, "stream: note visibility re-check failed")) }

	assert.Equal(t, 1, deliver("n1"))
	assert.Zero(t, deliver("n1"), "the DB must not be asked again right after a failure")
	assert.Equal(t, 1, deliver("n2"), "the pause is per subscription")
	assert.Equal(t, 1, warns(), "one log per connection and interval")

	now = now.Add(noteRecheckBackoff - time.Millisecond)
	assert.Zero(t, deliver("n1"))
	now = now.Add(time.Millisecond)
	assert.Equal(t, 1, deliver("n1"), "asked again after the pause")
	assert.Zero(t, deliver("n1"), "a repeated failure pauses again")
	assert.Equal(t, 1, warns())
	now = now.Add(noteRecheckWarnInterval)
	assert.Equal(t, 1, deliver("n1"))
	assert.Equal(t, 2, warns())
	assert.Zero(t, fc.writeCount())

	// 待っている間でも、フォローの一覧で見えると分かれば届く。
	conn.SetFollowingSnapshot(map[string]bool{"author": false})
	assert.Zero(t, deliver("n1"))
	require.Eventually(t, func() bool { return fc.writeCount() == 1 }, time.Second, 5*time.Millisecond)

	// 引いている間に外れた購読の記録は作り直さない。
	d.HandleClientMessage("un", json.RawMessage(`{"id":"n1"}`))
	d.noteRecheckFailed("n1", errors.New("late"))
	d.noteSubMu.Lock()
	_, gated := d.noteFollowGates["n1"]
	d.noteSubMu.Unlock()
	assert.False(t, gated)
}

func TestDispatcher_NoteRecheck_NotNeeded(t *testing.T) {
	cases := []struct {
		name   string
		viewer *model.User
		note   model.Note
	}{
		{name: "public note", viewer: &model.User{ID: "viewer"}, note: model.Note{UserID: "author", Visibility: model.NoteVisibilityPublic}},
		{name: "home note", viewer: &model.User{ID: "viewer"}, note: model.Note{UserID: "author", Visibility: model.NoteVisibilityHome}},
		{name: "specified note", viewer: &model.User{ID: "viewer"}, note: model.Note{UserID: "author", Visibility: model.NoteVisibilitySpecified}},
		{name: "own followers note", viewer: &model.User{ID: "author"}, note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}},
		{name: "anonymous public note", viewer: nil, note: model.Note{UserID: "author", Visibility: model.NoteVisibilityPublic}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vis := &switchableNoteVisibility{note: tc.note, visible: true}
			d, bus, fc, _ := newRecheckDispatcher(t, tc.viewer, vis)
			d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
			// 判定が変わっても、見直さないものは届き続ける。
			vis.set(false)
			bus.deliver("noteStream:n1", []byte(reactedEvent))

			require.Eventually(t, func() bool { return fc.writeCount() == 1 }, time.Second, 5*time.Millisecond)
			assert.Equal(t, 1, vis.callCount(), "no per-event re-check for notes whose visibility cannot change")
		})
	}
}

func TestDispatcher_NoteFollowGates_ClearedOnUnsubEvictAndClose(t *testing.T) {
	vis := &switchableNoteVisibility{note: model.Note{UserID: "author", Visibility: model.NoteVisibilityFollowers}, visible: true}
	d, _, _, _ := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	gates := func() int {
		d.noteSubMu.Lock()
		defer d.noteSubMu.Unlock()
		return len(d.noteFollowGates)
	}

	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
	require.Equal(t, 1, gates())
	d.HandleClientMessage("un", json.RawMessage(`{"id":"n1"}`))
	assert.Equal(t, 0, gates(), "unsubNote")

	for i := 0; i <= maxNoteSubsPerConnection; i++ {
		d.HandleClientMessage("s", json.RawMessage(`{"id":"n`+string(rune('a'+i%26))+string(rune('a'+i/26))+`"}`))
	}
	assert.Equal(t, maxNoteSubsPerConnection, gates(), "eviction")

	d.CloseAll()
	assert.Equal(t, 0, gates(), "CloseAll")
}

func TestDispatcher_DropNoteSub_Unknown(t *testing.T) {
	d := NewDispatcher(NewConnection("test", &model.User{ID: "viewer"}, newFakeConn()), nil, newStubBus())
	d.dropNoteSub("missing") // no panic
}

func TestNeedsFollowRecheck_NilInputs(t *testing.T) {
	assert.False(t, needsFollowRecheck(nil, &model.Note{Visibility: model.NoteVisibilityFollowers}))
	assert.False(t, needsFollowRecheck(&model.User{ID: "v"}, nil))
}

// deletedEvent is what NoteEventPublisher.PublishNoteDeleted publishes.
func deletedEvent(t *testing.T, n *model.Note) []byte {
	t.Helper()
	pub := &recordingPubSub{}
	NewNoteEventPublisher(pub).PublishNoteDeleted(n, time.Unix(0, 0))
	require.Equal(t, []string{"noteStream:" + n.ID}, pub.topics)
	return pub.payloads[0]
}

type recordingPubSub struct {
	topics   []string
	payloads [][]byte
}

func (p *recordingPubSub) Publish(_ context.Context, topic string, payload any) error {
	raw, err := json.Marshal(payload)
	p.topics, p.payloads = append(p.topics, topic), append(p.payloads, raw)
	return err
}

// 行が消えた後の deleted は、載っているノートで判定する (#4653)。
func TestDispatcher_FollowersNote_Deleted(t *testing.T) {
	viewer := "viewer"
	base := model.Note{ID: "n1", UserID: "author", Visibility: model.NoteVisibilityFollowers}
	mention, reply := base, base
	mention.Mentions = model.StringArray{"other", viewer}
	reply.ReplyUserID = &viewer
	down := errors.New("connection refused")
	cases := []struct {
		name    string
		payload []byte
		follows bool
		err     error
		want    int
		subbed  bool
	}{
		{name: "mentioned", payload: deletedEvent(t, &mention), want: 1, subbed: true},
		{name: "reply target", payload: deletedEvent(t, &reply), want: 1, subbed: true},
		{name: "mentioned while the DB is down", payload: deletedEvent(t, &mention), err: down, want: 1, subbed: true},
		{name: "follower missing from the snapshot", payload: deletedEvent(t, &base), follows: true, want: 1, subbed: true},
		{name: "no longer a follower", payload: deletedEvent(t, &base)},
		{name: "follow unknown", payload: deletedEvent(t, &base), err: down, subbed: true},
		{name: "event of an older process", payload: []byte(`{"type":"deleted","body":{"deletedAt":"1970-01-01T00:00:00Z"}}`), follows: true},
		{name: "other events ignore the note", payload: []byte(`{"type":"reacted","body":{},"note":{"userId":"author","visibility":"public"}}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vis := &switchableNoteVisibility{note: base, visible: true}
			d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: viewer}, vis)
			conn.SetFollowingSnapshot(map[string]bool{})
			d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
			vis.set(false)
			vis.setErr(tc.err)
			vis.follows = tc.follows

			bus.deliver("noteStream:n1", tc.payload)
			require.NoError(t, conn.Send("end"))
			// 送信は順に行われるので、目印が書かれた時点で、その前の分は出揃っている。
			var frames []string
			require.Eventually(t, func() bool {
				frames = frames[:0]
				fc.mu.Lock()
				defer fc.mu.Unlock()
				for _, w := range fc.writes {
					frames = append(frames, string(w))
				}
				return slices.Contains(frames, `"end"`)
			}, time.Second, 5*time.Millisecond)
			assert.Len(t, frames, tc.want+1)
			assert.Equal(t, tc.subbed, noteSubscribed(d, bus, "n1"))
		})
	}
}

// 直前の判定の失敗で待っている間でも、1 度しか来ない deleted は判定する。
func TestDispatcher_FollowersNote_DeletedIgnoresBackoff(t *testing.T) {
	n := &model.Note{ID: "n1", UserID: "author", Visibility: model.NoteVisibilityFollowers}
	vis := &switchableNoteVisibility{note: *n, visible: true}
	d, bus, fc, conn := newRecheckDispatcher(t, &model.User{ID: "viewer"}, vis)
	conn.SetFollowingSnapshot(map[string]bool{})
	now := time.Now()
	d.now = func() time.Time { return now }
	d.HandleClientMessage("s", json.RawMessage(`{"id":"n1"}`))
	vis.setErr(errors.New("connection refused"))
	bus.deliver("noteStream:n1", []byte(reactedEvent))
	require.Zero(t, fc.writeCount())

	vis.setErr(nil)
	vis.follows = true
	bus.deliver("noteStream:n1", deletedEvent(t, n))
	require.Eventually(t, func() bool { return fc.writeCount() == 1 }, time.Second, 5*time.Millisecond)
}

func TestNoteEventPublisher_PublishNoteDeleted(t *testing.T) {
	reply := "r"
	assert.JSONEq(t, `{
		"type": "deleted",
		"body": {"deletedAt": "1970-01-01T00:00:00Z"},
		"note": {"userId": "a", "visibility": "followers", "replyUserId": "r", "mentions": ["m"]}
	}`, string(deletedEvent(t, &model.Note{ID: "n1", UserID: "a", Visibility: model.NoteVisibilityFollowers,
		ReplyUserID: &reply, Mentions: model.StringArray{"m"}})))

	pub := &recordingPubSub{}
	p := NewNoteEventPublisher(pub)
	p.PublishNoteDeleted(nil, time.Now())
	p.PublishToNoteStream("n1", "", nil)
	p.PublishToNoteStream("", "reacted", nil)
	NewNoteEventPublisher(nil).PublishNoteDeleted(&model.Note{ID: "n1"}, time.Now())
	assert.Empty(t, pub.topics)
}
