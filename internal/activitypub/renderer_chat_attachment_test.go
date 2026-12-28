package activitypub

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

type failingEmojiResolver struct{ stubEmojiResolver }

func (*failingEmojiResolver) FindManyByNamesAndHost([]string, *string) ([]*model.Emoji, error) {
	return nil, errors.New("db down")
}

// chatRenders are the two ways a chat message is rendered. The rules about the
// attachment and the emoji are the same for both.
var chatRenders = map[string]func(*Renderer, *model.ChatMessage) (*Create, error){
	"direct": func(r *Renderer, m *model.ChatMessage) (*Create, error) {
		return r.RenderChatMessage(m, "https://example.com/users/alice", "https://remote.example/users/bob", "2026-12-28T00:00:00Z")
	},
	"room": func(r *Renderer, m *model.ChatMessage) (*Create, error) {
		return r.RenderChatRoomMessage(m, "https://example.com/users/alice", []string{"https://remote.example/users/bob"},
			"https://example.com/chat/rooms/room1", "2026-12-28T00:00:00Z")
	},
}

func chatFile() *model.DriveFile {
	webURL, webType, alt := "https://example.com/files/web.webp", "image/webp", "a cat"
	return &model.DriveFile{
		ID: "f1", Type: "image/png", URL: "https://example.com/files/a.png",
		WebpublicURL: &webURL, WebpublicType: &webType, Comment: &alt,
		IsSensitive: true, Properties: []byte(`{"width":4,"height":3}`),
	}
}

func TestRenderChat_FileOnlyMessageCarriesTheAttachment(t *testing.T) {
	fileID := "f1"
	for name, render := range chatRenders {
		for source, loaded := range map[string]*model.DriveFile{"read from the database": nil, "loaded with the message": chatFile()} {
			t.Run(name+"/"+source, func(t *testing.T) {
				r := newRenderer()
				if loaded == nil {
					r.SetFileResolver(&stubFileResolver{files: []*model.DriveFile{chatFile()}})
				} else {
					r.SetFileResolver(&stubFileResolver{err: errors.New("must not be read again")})
				}
				c, err := render(r, &model.ChatMessage{ID: "m1", FileID: &fileID, File: loaded})
				require.NoError(t, err)

				body, err := json.Marshal(c)
				require.NoError(t, err)
				var got struct {
					Object struct {
						Talk       bool             `json:"_misskey_talk"`
						Attachment []map[string]any `json:"attachment"`
					} `json:"object"`
				}
				require.NoError(t, json.Unmarshal(body, &got))
				assert.True(t, got.Object.Talk)
				require.Len(t, got.Object.Attachment, 1)
				assert.Equal(t, map[string]any{
					"type": "Document", "mediaType": "image/webp", "url": "https://example.com/files/web.webp",
					"name": "a cat", "sensitive": true, "width": 4.0, "height": 3.0,
				}, got.Object.Attachment[0])
			})
		}
	}
}

func TestRenderChat_UnreadableAttachmentIsAnError(t *testing.T) {
	fileID, text := "f1", "look"
	for name, render := range chatRenders {
		t.Run(name, func(t *testing.T) {
			r := newRenderer()
			dbErr := errors.New("db down")
			r.SetFileResolver(&stubFileResolver{err: dbErr})
			c, err := render(r, &model.ChatMessage{ID: "m1", Text: &text, FileID: &fileID})
			require.ErrorIs(t, err, dbErr)
			assert.Nil(t, c)
		})
	}
}

func TestRenderChat_DeletedAttachment(t *testing.T) {
	fileID, text := "f1", "look"
	for name, render := range chatRenders {
		t.Run(name, func(t *testing.T) {
			r := newRenderer()
			r.SetFileResolver(&stubFileResolver{})
			c, err := render(r, &model.ChatMessage{ID: "m1", Text: &text, FileID: &fileID})
			require.NoError(t, err)
			note := c.Object.(*Note)
			assert.Equal(t, "look", note.Content)
			assert.Empty(t, note.Attachment)

			_, err = render(r, &model.ChatMessage{ID: "m1", FileID: &fileID})
			require.ErrorIs(t, err, ErrChatAttachmentGone)
		})
	}
}

func TestRenderChat_CustomEmojiTags(t *testing.T) {
	text := "hi :blobcat: :blobcat: :secret: :unknown:"
	for name, render := range chatRenders {
		t.Run(name, func(t *testing.T) {
			r := newRenderer()
			r.SetEmojiResolver(&stubEmojiResolver{emojis: map[string]*model.Emoji{
				"blobcat": {Name: "blobcat", PublicURL: "https://example.com/blobcat.png"},
				"secret":  {Name: "secret", PublicURL: "https://example.com/secret.png", LocalOnly: true},
			}})
			c, err := render(r, &model.ChatMessage{ID: "m1", Text: &text})
			require.NoError(t, err)
			tags := c.Object.(*Note).Tag
			require.Len(t, tags, 1)
			tag := tags[0].(EmojiTag)
			assert.Equal(t, ":blobcat:", tag.Name)
			assert.Equal(t, "https://example.com/blobcat.png", tag.Icon.URL.String())

			r.SetEmojiResolver(&failingEmojiResolver{})
			_, err = render(r, &model.ChatMessage{ID: "m1", Text: &text})
			require.Error(t, err)
		})
	}
}

type failingEmojiKeys struct{ stubEmojiResolver }

func (*failingEmojiKeys) FindManyByKeys([]model.EmojiKey) ([]*model.Emoji, error) {
	return nil, errors.New("db down")
}

// #4638: a registered emoji directly followed by a letter or digit is sent as
// an emoji. A name that is not registered stays text.
func TestRenderChat_EmojiBeforeAlphanumerics(t *testing.T) {
	text := "hi :blobcat:abc :unknown:1"
	for name, render := range chatRenders {
		t.Run(name, func(t *testing.T) {
			r := newRenderer()
			r.SetEmojiResolver(&stubEmojiResolver{emojis: map[string]*model.Emoji{
				"blobcat": {Name: "blobcat", PublicURL: "https://example.com/blobcat.png"},
			}})
			c, err := render(r, &model.ChatMessage{ID: "m1", Text: &text})
			require.NoError(t, err)
			note := c.Object.(*Note)
			require.Len(t, note.Tag, 1)
			assert.Equal(t, ":blobcat:", note.Tag[0].(EmojiTag).Name)
			assert.Equal(t, "hi \u200b:blobcat:\u200babc :unknown:1", note.Content)
			assert.Equal(t, text, note.Source.Content)

			r.SetEmojiResolver(&failingEmojiKeys{})
			_, err = render(r, &model.ChatMessage{ID: "m1", Text: &text})
			require.Error(t, err)
		})
	}
}
