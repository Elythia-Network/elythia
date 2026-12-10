package avatardecoration

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

type stubCatalog struct {
	repository.AvatarDecorationRepository
	rows  []*model.AvatarDecoration
	err   error
	lists int
}

func (s *stubCatalog) List() ([]*model.AvatarDecoration, error) {
	s.lists++
	return s.rows, s.err
}

type stubEmoji map[string][2]string

func (s stubEmoji) LookupFederatedEmojiDecoration(id string) (string, string, bool) {
	e, ok := s[id]
	return e[0], e[1], ok
}

// Missing values take their defaults, entries without an id are skipped and
// non-finite numbers fall back to the default.
func TestParseStored_Defaults(t *testing.T) {
	got := ParseStored([]byte(`[{"id":"a"},{"angle":0.1},{"id":"b","angle":0.25,"flipH":true,"offsetX":0.1,"offsetY":-0.2,"scale":0.5,"opacity":0.4,"emojiName":"blob"},{"id":"c","remoteUrl":"https://remote.example/d.png"}]`))
	require.Len(t, got, 3)
	assert.Equal(t, StoredEntry{ID: "a", Scale: 1, Opacity: 1}, got[0])
	assert.Equal(t, StoredEntry{ID: "b", EmojiName: "blob", Angle: 0.25, FlipH: true, OffsetX: 0.1, OffsetY: -0.2, Scale: 0.5, Opacity: 0.4}, got[1])
	assert.Equal(t, "https://remote.example/d.png", got[2].RemoteURL)
	assert.Nil(t, ParseStored([]byte(`{`)))
	assert.Nil(t, ParseStored(nil))
}

// Only what the packer shows is sent: catalog entries that still exist and
// emoji the lookup still accepts, in the worn order. A remote entry is never
// sent back, even when its id happens to match a catalog row.
func TestFederationSource_Resolve(t *testing.T) {
	catalog := &stubCatalog{rows: []*model.AvatarDecoration{
		{ID: "d1", URL: "https://local.example/d1.png", Name: "one", Description: "first"},
	}}
	emoji := stubEmoji{"e1": {"https://local.example/emoji/blob.png", "blob_new"}}
	s := NewFederationSource(catalog, emoji)

	got, err := s.Resolve([]byte(`[
		{"id":"e1","emojiName":"blob_old","scale":0.5},
		{"id":"gone"},
		{"id":"e2","emojiName":"sensitive"},
		{"id":"d1","angle":0.25},
		{"id":"d1","remoteUrl":"https://remote.example/r.png"}
	]`))
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, FederatedImage{URL: "https://local.example/emoji/blob.png", Name: "blob_new"}, got[0].Image, "an emoji is sent by its current name and image")
	assert.Equal(t, 0.5, got[0].Scale)
	assert.Equal(t, FederatedImage{URL: "https://local.example/d1.png", Name: "one", Summary: "first"}, got[1].Image)
	assert.Equal(t, 0.25, got[1].Angle)
	assert.Equal(t, 1, catalog.lists, "the catalog is read once per collection")
}

// A catalog failure is an error, not an empty collection: an empty one would
// tell the receivers that every decoration was taken off.
func TestFederationSource_ResolveCatalogError(t *testing.T) {
	s := NewFederationSource(&stubCatalog{err: errors.New("db down")}, nil)
	_, err := s.Resolve([]byte(`[{"id":"d1"}]`))
	assert.Error(t, err)

	got, err := s.Resolve([]byte(`[]`))
	require.NoError(t, err)
	assert.Empty(t, got, "nothing worn needs no catalog")
}
