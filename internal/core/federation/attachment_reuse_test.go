package federation_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// newRelayImageResolver serves a note with one image whose author is unknown,
// with the ephemeral store wired. sensitive is the note's `sensitive`.
func newRelayImageResolver(t *testing.T, sensitive string) (*federation.Resolver, *testutil.MockDriveFileRepository) {
	t.Helper()
	r, _, _, _ := ephResolverDocs(t, map[string]string{
		"https://remote.example/notes/n1": `{"@context":"https://www.w3.org/ns/activitystreams","id":"https://remote.example/notes/n1","type":"Note",
			"attributedTo":"https://remote.example/users/alice","content":"x","sensitive":` + sensitive + `,
			"to":["https://www.w3.org/ns/activitystreams#Public"],` + ruleImage + `}`,
		"https://remote.example/users/alice": ephActorDoc,
	})
	files := testutil.NewMockDriveFileRepository()
	r.SetDriveFileRepo(files)
	return r, files
}

const reuseURL = "https://remote.example/files/a.png"

func reuseDoc(sensitive bool) []activitypub.Document {
	return []activitypub.Document{{Type: "Document", MediaType: "image/png", URL: reuseURL, Name: "mine", Sensitive: sensitive}}
}

// TestUpsertAttachments_ReusesOnlyTheAuthorsRow pins that a post never uses
// the row of another user or of nobody, even for the same URL.
func TestUpsertAttachments_ReusesOnlyTheAuthorsRow(t *testing.T) {
	r, _, files := newRuleResolver(t, nil)
	host, author := "remote.example", "alice-id"
	files.Files["0-other"] = &model.DriveFile{ID: "0-other", UserID: strPtr("other-id"), UserHost: &host, URI: strPtr(reuseURL), Comment: strPtr("theirs")}
	files.Files["1-ownerless"] = &model.DriveFile{ID: "1-ownerless", UserHost: &host, URI: strPtr(reuseURL)}

	first := r.UpsertAttachments(reuseDoc(false), &author, &host)
	require.Len(t, first, 1)
	created := files.Files[first[0]]
	require.NotNil(t, created.UserID)
	assert.Equal(t, author, *created.UserID)
	require.NotNil(t, created.Comment)
	assert.Equal(t, "mine", *created.Comment)
	assert.Equal(t, first, r.UpsertAttachments(reuseDoc(false), &author, &host), "the author's own row is reused")
}

// TestUpsertAttachments_ReusedRowBecomesSensitive pins that a reused row
// follows a new sensitive declaration, and never the other way.
func TestUpsertAttachments_ReusedRowBecomesSensitive(t *testing.T) {
	r, _, files := newRuleResolver(t, nil)
	host, author := "remote.example", "alice-id"
	files.Files["own"] = &model.DriveFile{ID: "own", UserID: &author, UserHost: &host, URI: strPtr(reuseURL)}

	require.Equal(t, []string{"own"}, r.UpsertAttachments(reuseDoc(false), &author, &host))
	assert.False(t, files.Files["own"].IsSensitive)
	require.Equal(t, []string{"own"}, r.UpsertAttachments(reuseDoc(true), &author, &host))
	assert.True(t, files.Files["own"].IsSensitive)
	require.Equal(t, []string{"own"}, r.UpsertAttachments(reuseDoc(false), &author, &host))
	assert.True(t, files.Files["own"].IsSensitive)
}

// TestResolveNoteEphemeral_ReusesOwnerlessRow pins that a relayed post reuses
// the ownerless row of its host without changing it, and no other one.
func TestResolveNoteEphemeral_ReusesOwnerlessRow(t *testing.T) {
	r, files := newRelayImageResolver(t, "true")
	files.Files["0-elsewhere"] = &model.DriveFile{ID: "0-elsewhere", UserHost: strPtr("elsewhere.example"), URI: strPtr(reuseURL)}
	files.Files["1-other"] = &model.DriveFile{ID: "1-other", UserID: strPtr("other-id"), UserHost: strPtr("remote.example"), URI: strPtr(reuseURL)}
	files.Files["2-relay"] = &model.DriveFile{ID: "2-relay", UserHost: strPtr("remote.example"), URI: strPtr(reuseURL)}

	note, err := r.ResolveNoteEphemeral("https://remote.example/notes/n1")
	require.NoError(t, err)
	assert.Equal(t, model.StringArray{"2-relay"}, note.FileIDs)
	assert.False(t, files.Files["2-relay"].IsSensitive, "nobody's row is not changed")
}

// TestUpdateRemoteNote_SwitchingToOwnRowIsNotAnEdit pins that an Update that
// only moves an attachment to the author's own row does not count as an edit,
// while a different file does.
func TestUpdateRemoteNote_SwitchingToOwnRowIsNotAnEdit(t *testing.T) {
	update := func(t *testing.T, oldURI *string) *model.Note {
		t.Helper()
		r, noteRepo, files := newRuleUpdateResolver(t, nil)
		files.Files["other"] = &model.DriveFile{ID: "other", UserID: strPtr("other-id"), URI: oldURI, Type: "image/png"}
		noteRepo.Notes["n1"].FileIDs = model.StringArray{"other"}
		noteRepo.Notes["n1"].Text = strPtr("same")
		got, err := r.UpdateRemoteNote([]byte(`{"@context":"https://www.w3.org/ns/activitystreams","id":"https://remote.example/notes/n1","type":"Note",
			"attributedTo":"https://remote.example/users/alice","content":"same",`+ruleImage+`}`), "")
		require.NoError(t, err)
		require.Len(t, got.FileIDs, 1)
		require.NotEqual(t, "other", got.FileIDs[0])
		return got
	}
	assert.Nil(t, update(t, strPtr(reuseURL)).UpdatedAt)
	for name, uri := range map[string]*string{"another file": strPtr("https://remote.example/files/z.png"), "no uri": nil} {
		t.Run(name, func(t *testing.T) {
			at := update(t, uri).UpdatedAt
			require.NotNil(t, at)
			assert.WithinDuration(t, time.Now(), *at, time.Minute)
		})
	}
}
