package users

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// users/gallery/posts and users/pages return nothing for a local user who
// deleted their account, except to moderators (#4385).
func TestContentLists_DeletedLocalUser(t *testing.T) {
	gone := &model.User{ID: "gone", Username: "gone", UsernameLower: "gone", IsDeleted: true}
	for _, tt := range []struct {
		name   string
		viewer *model.User
		want   int
	}{
		{"anonymous", nil, 0},
		{"user", &model.User{ID: "alice"}, 0},
		{"moderator", &model.User{ID: "mod"}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, userRepo := newTestHandler(t)
			h.SetModeratorChecker(visibilityModStub{modID: "mod"})
			userRepo.Users["gone"] = gone
			h.SetGalleryRepo(&stubGalleryRepo{posts: []*model.GalleryPost{
				{ID: "g1", UserID: "gone", Title: "t1", User: gone},
			}})
			pages := testutil.NewMockPageRepository()
			require.NoError(t, pages.Create(&model.Page{ID: "p1", UserID: "gone", Visibility: model.PageVisibilityPublic}))
			h.SetPageRepo(pages)

			for name, fn := range map[string]func() *http.Response{
				"gallery": func() *http.Response { return postStub(h.GalleryPosts, `{"userId":"gone"}`, tt.viewer).Result() },
				"pages":   func() *http.Response { return postStub(h.Pages, `{"userId":"gone"}`, tt.viewer).Result() },
			} {
				res := fn()
				require.Equal(t, http.StatusOK, res.StatusCode, name)
				var rows []map[string]any
				require.NoError(t, json.NewDecoder(res.Body).Decode(&rows), name)
				assert.Len(t, rows, tt.want, name)
			}
		})
	}
}

// A pinned note quoting a note kept after its local author deleted their
// account shows the quote with the quoted note blanked, except to moderators
// (#4385). The pinned note itself belongs to an active user and stays.
func TestFillDetailedExtras_PinnedQuoteOfDeletedLocalAuthor(t *testing.T) {
	for _, tt := range []struct {
		name       string
		viewer     *model.User
		wantHidden bool
	}{
		{"user", &model.User{ID: "viewer"}, true},
		{"moderator", &model.User{ID: "mod"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, userRepo := newTestHandler(t)
			h.SetModeratorChecker(visibilityModStub{modID: "mod"})
			owner := addTestUser(userRepo)
			gone := &model.User{ID: "gone", Username: "gone", UsernameLower: "gone", IsDeleted: true, AvatarDecorations: datatypes.JSON([]byte("[]"))}
			userRepo.Users["gone"] = gone
			piningRepo := testutil.NewMockUserNotePiningRepository()
			require.NoError(t, piningRepo.Create(&model.UserNotePining{ID: "p1", UserID: owner.ID, NoteID: "quote"}))
			h.SetPiningRepo(piningRepo)
			nr := h.noteRepo.(*testutil.MockNoteRepository)
			kept, quoting := "retained text", "quoting"
			target := &model.Note{ID: "kept", UserID: gone.ID, User: gone, Text: &kept, Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}"))}
			nr.Notes["kept"] = target
			nr.Notes["quote"] = &model.Note{ID: "quote", UserID: owner.ID, User: owner, Text: &quoting, Visibility: model.NoteVisibilityPublic,
				RenoteID: &target.ID, Renote: target, Reactions: datatypes.JSON([]byte("{}"))}

			profile := &model.UserProfile{UserID: owner.ID}
			d := (*entity.Packer)(nil).PackUserDetailed(owner, profile, h.idGen)
			h.FillDetailedExtras(context.Background(), tt.viewer, owner, profile, &d)

			require.Len(t, d.PinnedNotes, 1, "the pinned quote stays")
			pinned := d.PinnedNotes[0].(entity.NoteEntity)
			require.NotNil(t, pinned.Renote, "the quoted note is embedded")
			assert.Equal(t, tt.wantHidden, pinned.Renote.IsHidden)
			assert.Equal(t, tt.wantHidden, pinned.Renote.Text == nil)
		})
	}
}
