package chat

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
)

// The Web Push body keeps the attachment's id but not the DriveFile: the
// service worker does not read it, and it would eat into the size limit of a
// push body.
func TestPackMessagePush_DropsTheFile(t *testing.T) {
	s := &Service{}
	packed := map[string]any{
		"id":     "m1",
		"fileId": "file_x",
		"file":   map[string]any{"id": "file_x", "url": "https://media.example/photo.png"},
	}
	got := s.packMessagePush(packed, &model.User{ID: "alice", Username: "alice"}, nil)
	assert.NotContains(t, got, "file")
	assert.Equal(t, "file_x", got["fileId"])
	assert.Contains(t, packed, "file", "the main stream payload is left as it is")
}
