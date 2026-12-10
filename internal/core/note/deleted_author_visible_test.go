package note_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
)

// RequireVisible gates actions (favorites, clips, stream subscriptions), so a
// note kept after its local author deleted their account fails it for every
// viewer. The error still reads as a missing note to callers (#4385).
func TestQueryService_RequireVisible_DeletedLocalAuthor(t *testing.T) {
	svc, noteRepo, _ := newQueryService(t)
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "gone", Visibility: model.NoteVisibilityPublic,
		User: &model.User{ID: "gone", IsDeleted: true},
	}
	_, err := svc.RequireVisible(&model.User{ID: "viewer"}, "n1")
	require.ErrorIs(t, err, note.ErrNoteAuthorDeleted)
	require.ErrorIs(t, err, note.ErrNoteNotFound)
}

// A note kept after its local author deleted their account can't be renoted,
// quoted or replied to: the answer is the same as for a missing target (#4385).
func TestCreateService_DeletedLocalAuthorTargetIsNotFound(t *testing.T) {
	gone := &model.User{ID: "gone", IsDeleted: true}
	for _, tt := range []struct {
		name string
		in   func(note.CreateInput) note.CreateInput
		want error
	}{
		{"renote", func(in note.CreateInput) note.CreateInput { in.RenoteID = strPtr254("target"); return in }, note.ErrRenoteTargetNotFound},
		{"reply", func(in note.CreateInput) note.CreateInput { in.ReplyID = strPtr254("target"); return in }, note.ErrReplyTargetNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, noteRepo, _ := newCreateService(t)
			text := "kept"
			noteRepo.Notes["target"] = &model.Note{ID: "target", UserID: gone.ID, User: gone, Text: &text, Visibility: model.NoteVisibilityPublic}
			mine := "hi"
			_, err := svc.Create(tt.in(note.CreateInput{User: &model.User{ID: "u1"}, Text: &mine}))
			require.ErrorIs(t, err, tt.want)
		})
	}
}

type moderatorSet map[string]bool

func (m moderatorSet) IsModerator(userID string) bool { return m[userID] }

// Reads that start from one note (notes/renotes, notes/state) show a note kept
// after its local author deleted their account to moderators only. Actions
// (RequireVisible) stay closed to moderators too (#4385).
func TestQueryService_ReadsShowDeletedLocalAuthorToModerators(t *testing.T) {
	svc, noteRepo, _ := newQueryService(t)
	svc.SetModeratorChecker(moderatorSet{"mod": true})
	noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "gone", Visibility: model.NoteVisibilityPublic,
		User: &model.User{ID: "gone", IsDeleted: true},
	}
	mod, viewer := &model.User{ID: "mod"}, &model.User{ID: "viewer"}

	_, err := svc.State(viewer, "n1")
	require.ErrorIs(t, err, note.ErrNoteNotFound)
	_, err = svc.ListRenotes(viewer, "n1", "", "", 10)
	require.ErrorIs(t, err, note.ErrNoteNotFound)
	_, err = svc.State(nil, "n1")
	require.ErrorIs(t, err, note.ErrNoteNotFound)

	_, err = svc.State(mod, "n1")
	require.NoError(t, err)
	_, err = svc.ListRenotes(mod, "n1", "", "", 10)
	require.NoError(t, err)

	_, err = svc.RequireVisible(mod, "n1")
	require.ErrorIs(t, err, note.ErrNoteAuthorDeleted, "actions stay closed to moderators")
}
