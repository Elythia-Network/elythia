package stream

import (
	"context"
	"log/slog"
	"time"

	"github.com/elythia-network/elythia/internal/model"
)

const noteEventDeleted = "deleted"

// NoteEventPublisher emits arbitrary `{type, body}` envelopes on a note's
// pubsub topic (`noteStream:<noteID>`). The Dispatcher subscribes to this
// topic when a frontend client opens the corresponding noteStream channel
// and forwards events to the WebSocket as `{type: "noteUpdated", body:
// {id, type, body}}` — matching the Misskey TS upstream wire format.
//
// Used by core/poll.Service for the `pollVoted` event so frontend can
// update poll counts in real-time without a full reload (#690). Easy to
// extend to other note-scoped event types (reacted, etc.) by adding new call
// sites that invoke PublishToNoteStream with the correct type name. `deleted`
// goes through PublishNoteDeleted instead.
type NoteEventPublisher struct {
	pub PubSubPublisher
}

// NewNoteEventPublisher constructs a NoteEventPublisher around the given
// PubSubPublisher.
func NewNoteEventPublisher(pub PubSubPublisher) *NoteEventPublisher {
	return &NoteEventPublisher{pub: pub}
}

// PublishToNoteStream wraps body into a {type, body} envelope and publishes
// it to `noteStream:<noteID>`. Failures are best-effort and only logged at
// warn level (the underlying action — vote / reaction — has already
// succeeded; losing the streaming nudge degrades to "user must reload").
func (p *NoteEventPublisher) PublishToNoteStream(noteID string, eventType string, body any) {
	if eventType == "" {
		return
	}
	p.publish(noteID, eventType, map[string]any{
		"type": eventType,
		"body": body,
	})
}

// deletedNote is the part of a deleted note that decides who may be told
// about the deletion. It stays between the servers: the Dispatcher never sends
// it to a client.
//
// `deleted` は行を消した後に流れるので、受けた側はノートを引き直せない (#4653)。
type deletedNote struct {
	UserID      string               `json:"userId"`
	Visibility  model.NoteVisibility `json:"visibility"`
	ReplyUserID *string              `json:"replyUserId"`
	Mentions    []string             `json:"mentions"`
}

// PublishNoteDeleted publishes the `deleted` event of n, the last state of the
// row that was just removed.
func (p *NoteEventPublisher) PublishNoteDeleted(n *model.Note, deletedAt time.Time) {
	if n == nil {
		return
	}
	p.publish(n.ID, noteEventDeleted, map[string]any{
		"type": noteEventDeleted,
		"body": map[string]any{"deletedAt": deletedAt.UTC().Format(time.RFC3339Nano)},
		"note": deletedNote{
			UserID:      n.UserID,
			Visibility:  n.Visibility,
			ReplyUserID: n.ReplyUserID,
			Mentions:    n.Mentions,
		},
	})
}

func (p *NoteEventPublisher) publish(noteID, eventType string, envelope map[string]any) {
	if p.pub == nil || noteID == "" {
		return
	}
	if err := p.pub.Publish(context.Background(), "noteStream:"+noteID, envelope); err != nil {
		slog.Warn("note event publisher: publish failed",
			"noteId", noteID, "type", eventType, "err", err)
	}
}
