package stream

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changingLookup serves every snapshot lookup of the Manager from one store.
// onFirstRead runs after the first read took its value and before the value is
// returned, which is where a change made while a connection is being set up
// lands.
type changingLookup struct {
	mu          sync.Mutex
	changed     bool
	reads       int
	onFirstRead func()
}

func (l *changingLookup) read() bool {
	l.mu.Lock()
	v := l.changed
	l.reads++
	first := l.reads == 1
	l.mu.Unlock()
	if first && l.onFirstRead != nil {
		l.onFirstRead()
	}
	return v
}

func (l *changingLookup) change() {
	l.mu.Lock()
	l.changed = true
	l.mu.Unlock()
}

func (l *changingLookup) HardMutedWordsForUser(string) []byte {
	if l.read() {
		return []byte(`["new"]`)
	}
	return []byte(`["old"]`)
}

func (l *changingLookup) FollowingSnapshotForUser(string) map[string]bool {
	return map[string]bool{"bob": l.read()}
}

func (l *changingLookup) MuteBlockSnapshotForUser(string) *MuteBlockSnapshot {
	if l.read() {
		return muteSnapshot("bob")
	}
	return muteSnapshot()
}

// 接続の確立中に届いた変更が、その接続に反映される。読み終わった値が古くても、通知で
// 取り直した新しい値を上書きしない。
func TestManager_Accept_AppliesChangesDuringSetup(t *testing.T) {
	cases := []struct {
		name    string
		wire    func(*Manager, *changingLookup)
		topic   string
		payload any
		isNew   func(*Connection) bool
	}{
		{
			name:    "hardMutedWords",
			wire:    func(m *Manager, l *changingLookup) { m.hardMute = l },
			topic:   WordMuteReloadTopic,
			payload: WordMuteReloadPayload{UserID: "alice"},
			isNew:   func(c *Connection) bool { return string(c.HardMuteRules()) == `["new"]` },
		},
		{
			name:    "following",
			wire:    func(m *Manager, l *changingLookup) { m.followingLookup = l },
			topic:   RelationReloadTopic,
			payload: RelationReloadPayload{UserID: "alice", Scope: RelationScopeFollowing},
			isNew:   func(c *Connection) bool { return c.FollowingSnapshot()["bob"] },
		},
		{
			name:    "mute and block",
			wire:    func(m *Manager, l *changingLookup) { m.muteBlockLookup = l },
			topic:   RelationReloadTopic,
			payload: RelationReloadPayload{UserID: "alice", Scope: RelationScopeMuteBlock},
			isNew: func(c *Connection) bool {
				_, ok := c.MuteBlockSnapshot().Muting["bob"]
				return ok
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bus := newStubBus()
			m := NewManager(NewRegistry(), bus, nil, nil, nil, nil)
			m.SetNoteVisibilityChecker(allowAllNoteVisibility{})
			m.SubscribeWordMuteReload()
			m.SubscribeRelationReload()
			payload, err := json.Marshal(tc.payload)
			require.NoError(t, err)
			lookup := &changingLookup{}
			lookup.onFirstRead = func() {
				lookup.change()
				bus.deliver(tc.topic, payload)
			}
			tc.wire(m, lookup)

			ws := dialManager(t, m)()
			// subNoteが処理されたら、接続の開始時の読み込みはすべて終わっている。
			require.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"s","body":{"id":"n1"}}`)))
			require.Eventually(t, func() bool {
				bus.mu.Lock()
				defer bus.mu.Unlock()
				_, ok := bus.subs["noteStream:n1"]
				return ok
			}, 5*time.Second, 5*time.Millisecond)

			conns := m.connectionsOf("alice")
			require.Len(t, conns, 1)
			assert.True(t, tc.isNew(conns[0]), "the change made during the setup must be applied")
		})
	}
}

// 取り直しが重なったときも、最後に始まった読み込みの値が残る。
func TestConnection_OverlappingLoadsKeepTheLatest(t *testing.T) {
	c := NewConnection("c1", nil, newFakeConn())

	older, newer := c.beginMuteBlockLoad(), c.beginMuteBlockLoad()
	newer(muteSnapshot("bob"))
	older(muteSnapshot())
	assert.Contains(t, c.MuteBlockSnapshot().Muting, "bob")

	// 順に終わったときは、後の値で置き換わる。
	older, newer = c.beginMuteBlockLoad(), c.beginMuteBlockLoad()
	older(muteSnapshot("carol"))
	assert.Contains(t, c.MuteBlockSnapshot().Muting, "carol")
	newer(muteSnapshot())
	assert.Empty(t, c.MuteBlockSnapshot().Muting)
}

// 閉じると決まった接続や匿名の接続では読まない。
func TestManager_LoadSnapshots_SkipsClosingAndAnonymous(t *testing.T) {
	m, _, fl, ml := newRelationManager(t)
	c := registerConn(t, m, "c1", "alice")
	c.Close()
	m.loadSnapshots(c)
	m.loadSnapshots(NewConnection("c2", nil, newFakeConn()))
	assert.Zero(t, fl.calls)
	assert.Zero(t, ml.calls)
}
