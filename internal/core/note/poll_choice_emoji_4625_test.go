package note_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
)

// #4625: the emoji used only in a poll choice are stored too, so that the
// federated note carries their images.
func TestCreateAndEdit_CollectPollChoiceEmoji(t *testing.T) {
	svc, noteRepo, polls := newCreateService(t)
	user := &model.User{ID: "user1", Username: "alice"}

	text, cw := ":body:", ":cw:"
	poll := &note.PollInput{Choices: []string{":yes: ok", "plain", ":body: :no:"}}
	created, err := svc.Create(note.CreateInput{User: user, Text: &text, CW: &cw, Poll: poll})
	require.NoError(t, err)
	assert.Equal(t, []string{"body", "cw", "yes", "no"}, []string(created.Emojis))

	off, err := svc.Create(note.CreateInput{User: user, Text: &text, Poll: poll, NoExtractEmojis: true})
	require.NoError(t, err)
	assert.Empty(t, off.Emojis)

	// 編集では投票を変えられないので、選択肢は保存済みのものを読む。
	saved, err := polls.FindByNoteID(created.ID)
	require.NoError(t, err)
	require.Equal(t, poll.Choices, []string(saved.Choices))
	require.True(t, noteRepo.Notes[created.ID].HasPoll)
	edited := ":after:"
	got, err := svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &edited})
	require.NoError(t, err)
	assert.Equal(t, []string{"after", "yes", "body", "no"}, []string(got.Emojis))
}
