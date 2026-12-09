package reaction_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/reaction"
	"github.com/elythia-network/elythia/internal/model"
)

// A note kept after its local author deleted their account can't be reacted
// to: the answer is the same as for a missing note (#4385).
func TestService_Create_DeletedLocalAuthorIsNotFound(t *testing.T) {
	svc, noteRepo, reactRepo, _, _ := newService(t)
	n := seedNote(noteRepo, "n1", "gone", model.NoteVisibilityPublic)
	n.User = &model.User{ID: "gone", IsDeleted: true}

	_, err := svc.Create(&model.User{ID: "viewer"}, "n1", "👍")
	require.ErrorIs(t, err, reaction.ErrNoteNotFound)
	require.Empty(t, reactRepo.Reactions, "no reaction row is written")
}

// A deleted remote author is not affected: remote deletions remove the notes.
func TestService_Create_DeletedRemoteAuthorIsAllowed(t *testing.T) {
	svc, noteRepo, _, _, _ := newService(t)
	host := "remote.example"
	n := seedNote(noteRepo, "n1", "remote", model.NoteVisibilityPublic)
	n.User = &model.User{ID: "remote", Host: &host, IsDeleted: true}

	_, err := svc.Create(&model.User{ID: "viewer"}, "n1", "👍")
	require.NoError(t, err)
}
