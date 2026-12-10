package notehide

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
)

func TestHideDeletedLocalEmbeds(t *testing.T) {
	remote := "remote.example"
	gone := &model.User{ID: "gone", IsDeleted: true}
	goneRemote := &model.User{ID: "gone-remote", IsDeleted: true, Host: &remote}
	text := "retained"

	n := &model.Note{Reply: &model.Note{User: gone}, Renote: &model.Note{User: goneRemote}}
	packed := &entity.NoteEntity{Reply: &entity.NoteEntity{Text: &text}, Renote: &entity.NoteEntity{Text: &text}}
	HideDeletedLocalEmbeds(n, packed)
	assert.True(t, packed.Reply.IsHidden, "a deleted local author's reply target is blanked")
	assert.Nil(t, packed.Reply.Text)
	assert.False(t, packed.Renote.IsHidden, "a deleted remote author is not affected")

	n = &model.Note{Renote: &model.Note{User: gone}}
	packed = &entity.NoteEntity{Renote: &entity.NoteEntity{Text: &text}}
	HideDeletedLocalEmbeds(n, packed)
	assert.True(t, packed.Renote.IsHidden, "a deleted local author's renote target is blanked")

	assert.NotPanics(t, func() {
		HideDeletedLocalEmbeds(nil, packed)
		HideDeletedLocalEmbeds(n, nil)
	})
}
