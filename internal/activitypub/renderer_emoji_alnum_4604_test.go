package activitypub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
)

// #4604: the HTML reads the custom emoji stored with the text, so an emoji
// followed by a letter is separated from it like any other emoji.
func TestRenderer_EmojiFollowedByAlnum(t *testing.T) {
	r := newRenderer()
	idGen := newIDGen(t)
	text := ":blob:a :other:a"
	n := &model.Note{
		ID:         idGen.Generate(time.Now()),
		UserID:     "author",
		Text:       &text,
		Emojis:     model.StringArray{"blob"},
		Visibility: model.NoteVisibilityPublic,
	}
	assert.Equal(t, "\u200b:blob:\u200ba :other:a", mustRenderNote(t, r, n, idGen).Content)

	u := &model.User{ID: "u1", Username: "alice", Emojis: model.StringArray{"blob"}}
	p := r.RenderPerson(u, &model.UserProfile{UserID: "u1", Description: &text}, "PUBKEY", nil)
	assert.Equal(t, "\u200b:blob:\u200ba :other:a", p.Summary.String())
}
