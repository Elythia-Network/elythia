package notification

import (
	"context"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingHardMute mutes every note and records whose notification it judged.
type recordingHardMute struct{ calls []string }

func (r *recordingHardMute) IsNoteHardMuted(notifieeID string, load func() (*model.Note, error)) bool {
	n, err := load()
	if err != nil {
		return false
	}
	r.calls = append(r.calls, notifieeID+":"+n.ID)
	return true
}

// Only the notifications that show someone's note are judged (#4612).
func TestCreate_HardMute(t *testing.T) {
	svc := newTestSvc(t)
	mute := &recordingHardMute{}
	svc.SetHardMuteChecker(mute)
	ctx := context.Background()
	src := LoadedNoteSource(&model.Note{ID: "n1", UserID: "bob"})

	for _, typ := range []Type{TypeReply, TypeMention, TypeQuote, TypeNote, TypePollEnded} {
		mute.calls = nil
		n, err := svc.Create(ctx, CreateInput{NotifieeID: "alice", NotifierID: "bob", Type: typ, NoteID: "n1", NoteSource: src})
		require.NoError(t, err)
		assert.Nil(t, n, typ)
		assert.Equal(t, []string{"alice:n1"}, mute.calls, typ)

		// ノートを渡さない通知は止めない
		n, err = svc.Create(ctx, CreateInput{NotifieeID: "alice", NotifierID: "bob", Type: typ, NoteID: "n1"})
		require.NoError(t, err)
		assert.NotNil(t, n, typ)
	}
	mute.calls = nil
	for _, typ := range []Type{TypeRenote, TypeReaction, TypeScheduledNotePosted} {
		n, err := svc.Create(ctx, CreateInput{NotifieeID: "alice", NotifierID: "bob", Type: typ, NoteID: "n1", NoteSource: src})
		require.NoError(t, err)
		assert.NotNil(t, n, typ)
	}
	assert.Empty(t, mute.calls)
}
