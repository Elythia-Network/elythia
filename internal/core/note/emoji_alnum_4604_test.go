package note_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type failingEmojiFinder struct{ err error }

func (f failingEmojiFinder) FindManyByKeys([]model.EmojiKey) ([]*model.Emoji, error) {
	return nil, f.err
}

// #4604: the names of an emoji code followed by a letter or digit are stored
// only for the existing local emoji.
func TestCreateAndEdit_CollectEmojiFollowedByAlnum(t *testing.T) {
	svc, _, _ := newCreateService(t)
	host := "remote.example"
	emojis := testutil.NewMockEmojiRepository()
	require.NoError(t, emojis.Create(&model.Emoji{ID: "1", Name: "blob"}))
	require.NoError(t, emojis.Create(&model.Emoji{ID: "2", Name: "cat"}))
	require.NoError(t, emojis.Create(&model.Emoji{ID: "3", Name: "far", Host: &host}))
	svc.SetEmojiFinder(emojis)
	user := &model.User{ID: "user1", Username: "alice"}

	text, cw := ":blob:a :far:a :none:a 12:34:56 :plain:", ":cat:1"
	created, err := svc.Create(note.CreateInput{User: user, Text: &text, CW: &cw})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob", "plain", "cat"}, []string(created.Emojis))

	edited := "x:blob:a :cat:2"
	got, err := svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &edited})
	require.NoError(t, err)
	assert.Equal(t, []string{"cat"}, []string(got.Emojis))
}

// 絵文字があるかを確かめられないまま書くと、画面では絵文字なのに連合先へは
// 絵文字の情報が届かないノートになる。
func TestCreateAndEdit_EmojiLookupFailure(t *testing.T) {
	svc, noteRepo, _ := newCreateService(t)
	user := &model.User{ID: "user1", Username: "alice"}
	text := "before"
	created, err := svc.Create(note.CreateInput{User: user, Text: &text})
	require.NoError(t, err)

	boom := errors.New("db down")
	svc.SetEmojiFinder(failingEmojiFinder{err: boom})
	bad := ":blob:a"
	_, err = svc.Create(note.CreateInput{User: user, Text: &bad})
	require.ErrorIs(t, err, boom)
	assert.Len(t, noteRepo.Notes, 1)
	_, err = svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &bad})
	require.ErrorIs(t, err, boom)
	assert.Equal(t, "before", *noteRepo.Notes[created.ID].Text)
}

// 絵文字として読むと、その後ろは URL になる。画面で URL の中にしか無い `@` と `#` を、
// メンションやハッシュタグとして扱わない (通知や配送が行かないように)。
func TestCreateAndEdit_URLAfterEmojiHasNoMentionOrTag(t *testing.T) {
	svc, _, _ := newCreateService(t)
	emojis := testutil.NewMockEmojiRepository()
	require.NoError(t, emojis.Create(&model.Emoji{ID: "1", Name: "blob"}))
	svc.SetEmojiFinder(emojis)
	users := testutil.NewMockUserRepository()
	users.Users["alice"] = &model.User{ID: "alice", Username: "alice", UsernameLower: "alice"}
	users.Users["bob"] = &model.User{ID: "bob", Username: "bob", UsernameLower: "bob"}
	svc.SetUserRepo(users)
	user := &model.User{ID: "author", Username: "author"}

	text := ":blob:https://example.com/@alice/#shown @bob #real"
	created, err := svc.Create(note.CreateInput{User: user, Text: &text})
	require.NoError(t, err)
	assert.Equal(t, []string{"bob"}, []string(created.Mentions))
	assert.Equal(t, []string{"real"}, []string(created.Tags))

	// 絵文字が無ければ文字のままなので、今までどおり拾う。
	unknown := ":none:https://example.com/@alice @bob"
	got, err := svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &unknown})
	require.NoError(t, err)
	assert.Equal(t, []string{"alice", "bob"}, []string(got.Mentions))

	got, err = svc.Edit(note.EditInput{User: user, NoteID: created.ID, Text: &text})
	require.NoError(t, err)
	assert.Equal(t, []string{"bob"}, []string(got.Mentions))
	assert.Equal(t, []string{"real"}, []string(got.Tags))
}
