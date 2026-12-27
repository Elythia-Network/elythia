package user_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type failingEmojiFinder struct{ err error }

func (f failingEmojiFinder) FindManyByKeys([]model.EmojiKey) ([]*model.Emoji, error) {
	return nil, f.err
}

// #4604: every profile text collects an existing emoji followed by a letter or
// digit, and only once.
func TestService_UpdateProfile_EmojisFollowedByAlnum(t *testing.T) {
	svc, repo, _, _ := newFullSvc(t)
	repo.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
	emojis := testutil.NewMockEmojiRepository()
	for _, name := range []string{"inname", "indesc", "inkey", "inval", "inmsg"} {
		require.NoError(t, emojis.Create(&model.Emoji{ID: name, Name: name}))
	}
	svc.SetEmojiFinder(emojis)

	_, err := svc.UpdateProfile("u1", user.UpdateInput{
		Name:            ptr(ptr(":inname:a :none:a :plain:")),
		Description:     ptr(ptr(":indesc:1")),
		Fields:          &[]user.FieldItem{{Name: ":inkey:b", Value: ":inval:c"}},
		FollowedMessage: ptr(ptr(":inmsg:d")),
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"inname", "plain", "indesc", "inkey", "inval", "inmsg"}, []string(repo.Users["u1"].Emojis))
}

func TestService_UpdateProfile_EmojiLookupFailure(t *testing.T) {
	svc, repo, _, _ := newFullSvc(t)
	repo.Users["u1"] = &model.User{ID: "u1", Username: "alice", Emojis: model.StringArray{"keep"}}
	boom := errors.New("db down")
	svc.SetEmojiFinder(failingEmojiFinder{err: boom})

	_, err := svc.UpdateProfile("u1", user.UpdateInput{Name: ptr(ptr(":blob:a"))})
	require.ErrorIs(t, err, boom)
	assert.Equal(t, []string{"keep"}, []string(repo.Users["u1"].Emojis))
}

// 絵文字の後ろの URL の中の `#` は、画面ではタグではないので集めない。
func TestService_UpdateProfile_TagsWithEmojiFollowedByURL(t *testing.T) {
	svc, repo, _, _ := newFullSvc(t)
	repo.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
	emojis := testutil.NewMockEmojiRepository()
	require.NoError(t, emojis.Create(&model.Emoji{ID: "1", Name: "blob"}))
	svc.SetEmojiFinder(emojis)

	_, err := svc.UpdateProfile("u1", user.UpdateInput{Description: ptr(ptr(":blob:https://example.com/#inside #real"))})
	require.NoError(t, err)
	assert.Equal(t, []string{"real"}, []string(repo.Users["u1"].Tags))
}
