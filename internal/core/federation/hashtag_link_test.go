package federation_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

const hashtagLinkContent = `<p><a href=\"https://remote.example/tags/go\">#go</a> <a href=\"https://git.example/i/1\">#1</a></p>`

const hashtagLinkText = "#go [#1](https://git.example/i/1)"

// A link is a hashtag only when the note carries a Hashtag tag of that name.
func TestIngestNote_HashtagLinksFollowTheTagArray(t *testing.T) {
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	r := federation.NewResolverNilDeps(testutil.NewMockUserRepository(), testutil.NewMockNoteRepository(),
		activitypub.NewURLBuilder("https://example.com"), &stubFetcher{body: []byte(sampleActor)}, idGen)
	note, err := r.IngestNote([]byte(`{
		"id": "https://remote.example/notes/hl1", "type": "Note",
		"attributedTo": "https://remote.example/users/alice",
		"content": "` + hashtagLinkContent + `",
		"to": ["https://www.w3.org/ns/activitystreams#Public"],
		"tag": [{"type": "Hashtag", "name": "#go"}]
	}`))
	require.NoError(t, err)
	require.NotNil(t, note.Text)
	assert.Equal(t, hashtagLinkText, *note.Text)
}

// An edit converts the links the same way.
func TestUpdateRemoteNote_HashtagLinksFollowTheTagArray(t *testing.T) {
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	noteRepo := testutil.NewMockNoteRepository()
	uri, host := "https://remote.example/notes/hl2", "remote.example"
	noteRepo.Notes["hl2"] = &model.Note{ID: "hl2", URI: &uri, UserID: "alice-id", UserHost: &host}
	r := federation.NewResolverNilDeps(testutil.NewMockUserRepository(), noteRepo,
		activitypub.NewURLBuilder("https://example.com"), &stubFetcher{}, idGen)
	note, err := r.UpdateRemoteNote([]byte(`{
		"id": "`+uri+`", "type": "Note",
		"attributedTo": "https://remote.example/users/alice",
		"content": "`+hashtagLinkContent+`",
		"tag": [{"type": "Hashtag", "name": "#go"}]
	}`), "")
	require.NoError(t, err)
	require.NotNil(t, note.Text)
	assert.Equal(t, hashtagLinkText, *note.Text)
}

// The bio of an actor uses the actor's own tag array.
func TestResolveActor_SummaryHashtagLinksFollowTheTagArray(t *testing.T) {
	r, repo := newResolver(t, `{ "@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://remote.example/users/alice", "type": "Person",
		"preferredUsername": "alice",
		"inbox": "https://remote.example/users/alice/inbox",
		"summary": "`+hashtagLinkContent+`",
		"tag": [{"type": "Hashtag", "name": "#go"}],
		"publicKey": {"publicKeyPem": "FAKE"}
	}`, nil)
	user, err := r.ResolveActor("https://remote.example/users/alice")
	require.NoError(t, err)
	profile, err := repo.FindProfileByUserID(user.ID)
	require.NoError(t, err)
	require.NotNil(t, profile.Description)
	assert.Equal(t, hashtagLinkText, *profile.Description)
}
