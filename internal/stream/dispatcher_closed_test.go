package stream

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// closingVisibility runs onCheck while a subNote is being processed, before
// the subscription is registered.
type closingVisibility struct{ onCheck func() }

func (c closingVisibility) RecheckVisible(*model.User, string) error      { return nil }
func (c closingVisibility) RecheckDeleted(*model.User, *model.Note) error { return nil }

func (c closingVisibility) RequireVisible(_ *model.User, id string) (*model.Note, error) {
	c.onCheck()
	return &model.Note{ID: id, UserID: "bob", Visibility: model.NoteVisibilityFollowers}, nil
}

// TestDispatcher_SubNoteAfterCloseLeavesNothing pins that a subNote whose
// visibility check outlives the connection does not subscribe.
func TestDispatcher_SubNoteAfterCloseLeavesNothing(t *testing.T) {
	for _, closes := range []bool{true, false} {
		bus := newBlockingBus()
		close(bus.release)
		d := NewDispatcher(NewConnection("c1", &model.User{ID: "alice"}, newFakeConn()), NewRegistry(), bus)
		d.SetNoteVisibilityChecker(closingVisibility{onCheck: func() {
			if closes {
				d.CloseAll()
			}
		}})
		d.HandleClientMessage("subNote", json.RawMessage(`{"id":"n1"}`))
		want := 1
		if closes {
			want = 0
		}
		assert.Equal(t, want, bus.liveHandlers(), "closes = %v", closes)
		assert.Len(t, d.noteSubs, want)
		assert.Len(t, d.noteFollowGates, want)
	}
}

// TestDispatcher_ConnectAfterCloseLeavesNothing pins that a connect processed
// after the connection closed creates no channel, while one that is being
// set up when it closes is torn down.
func TestDispatcher_ConnectAfterCloseLeavesNothing(t *testing.T) {
	bus := newBlockingBus()
	close(bus.release)
	var d *Dispatcher
	created, closeInFactory := 0, false
	var last *fakeChannel
	registry := NewRegistry()
	registry.Register("test", func(ctx ChannelContext) Channel {
		created++
		if closeInFactory {
			d.CloseAll()
		}
		last = &fakeChannel{ctx: ctx}
		return last
	})
	connect := json.RawMessage(`{"id":"abc","channel":"test"}`)
	newDispatcher := func() *Dispatcher {
		return NewDispatcher(NewConnection("c1", &model.User{ID: "alice"}, newFakeConn()), registry, bus)
	}

	d = newDispatcher()
	d.HandleClientMessage("connect", connect)
	require.Equal(t, 1, bus.liveHandlers())
	require.Len(t, last.subscribed, 1)
	d.CloseAll()
	assert.Equal(t, 1, last.disposeCount)
	d.HandleClientMessage("connect", connect)
	assert.Equal(t, 1, created, "a channel was created after the close")
	assert.Equal(t, 0, bus.liveHandlers())
	assert.Empty(t, d.channels)

	closeInFactory = true
	d = newDispatcher()
	d.HandleClientMessage("connect", connect)
	assert.Equal(t, 2, created)
	// Dispose されないチャンネルは、始めてもいけない。
	assert.Empty(t, last.subscribed, "the channel was started after the close")
	assert.Equal(t, 0, bus.liveHandlers())
	assert.Empty(t, d.channels)
}
