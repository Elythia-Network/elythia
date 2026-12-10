package users

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/api/notehide"
	"github.com/elythia-network/elythia/internal/core/moderationlog"
	coreuser "github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

type recordedModLog struct {
	moderatorID  string
	logType      moderationlog.LogType
	info         map[string]any
	targetUserID string
	window       time.Duration
}

type recordingModLog struct {
	mu      sync.Mutex
	entries []recordedModLog
}

func (r *recordingModLog) LogUnlessRecent(_ context.Context, moderatorID string, t moderationlog.LogType, info map[string]any, targetUserID string, window time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, recordedModLog{moderatorID: moderatorID, logType: t, info: info, targetUserID: targetUserID, window: window})
}

// adminNotesFixture wires a target user "target" who blocks the moderator
// "mod", and returns the handler, note repository and moderation log.
func adminNotesFixture(t *testing.T) (*Handler, *testutil.MockNoteRepository, *recordingModLog) {
	t.Helper()
	h, userRepo := newTestHandler(t)
	host := "remote.example"
	userRepo.Users["target"] = &model.User{ID: "target", Username: "target", UsernameLower: "target", Host: &host, AvatarDecorations: datatypes.JSON([]byte("[]"))}
	userRepo.Users["mod"] = &model.User{ID: "mod", Username: "mod", UsernameLower: "mod", AvatarDecorations: datatypes.JSON([]byte("[]"))}
	h.SetUserRepo(userRepo)
	wireBlock(h, "target", "mod")
	log := &recordingModLog{}
	h.SetModLog(log)
	return h, h.noteRepo.(*testutil.MockNoteRepository), log
}

func targetNote(id string, vis model.NoteVisibility) *model.Note {
	return &model.Note{ID: id, UserID: "target", Visibility: vis}
}

var moderatorViewer = &model.User{ID: "mod", Username: "mod"}

// A moderator blocked by the user still gets the public and home notes, which
// users/notes answers with an empty list (#3424).
func TestAdminNotes_IgnoresBlockFromTarget(t *testing.T) {
	h, notes, _ := adminNotesFixture(t)
	notes.Notes["pub"] = targetNote("pub", model.NoteVisibilityPublic)
	notes.Notes["home"] = targetNote("home", model.NoteVisibilityHome)

	normal := postStub(h.Notes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, normal.Code)
	assert.Empty(t, idSetOf(t, normal.Body.Bytes()), "users/notes keeps the block")

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, map[string]bool{"pub": true, "home": true}, idSetOf(t, rec.Body.Bytes()))
}

// Followers-only and direct notes stay out even when the moderator follows
// the user, is a recipient or is mentioned: the exception is the block only.
func TestAdminNotes_KeepsVisibilityLimits(t *testing.T) {
	h, notes, _ := adminNotesFixture(t)
	notes.Following = map[string][]string{"mod": {"target"}}
	notes.Notes["pub"] = targetNote("pub", model.NoteVisibilityPublic)
	notes.Notes["followers"] = targetNote("followers", model.NoteVisibilityFollowers)
	direct := targetNote("direct", model.NoteVisibilitySpecified)
	direct.VisibleUserIDs = []string{"mod"}
	notes.Notes["direct"] = direct
	mentioned := targetNote("mentioned", model.NoteVisibilityFollowers)
	mentioned.Mentions = []string{"mod"}
	notes.Notes["mentioned"] = mentioned

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, map[string]bool{"pub": true}, idSetOf(t, rec.Body.Bytes()))
}

// Suspended users and local users who deleted their account are investigated
// too; users/notes hides the latter from everyone but moderators (#4385).
func TestAdminNotes_ListsSuspendedAndDeletedUsers(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(u *model.User)
	}{
		{"suspended", func(u *model.User) { u.IsSuspended = true }},
		{"deleted local", func(u *model.User) { u.IsDeleted = true; u.Host = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, notes, _ := adminNotesFixture(t)
			u, err := h.userService.ShowByID("target")
			require.NoError(t, err)
			tc.set(u.User)
			notes.Notes["pub"] = targetNote("pub", model.NoteVisibilityPublic)

			rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, map[string]bool{"pub": true}, idSetOf(t, rec.Body.Bytes()))
		})
	}
}

// Every read, with or without a cursor, asks the log to record the moderator
// and the target once per window; the log itself drops the repeats. Deciding
// by the cursor would let a future untilId read the newest notes unrecorded.
func TestAdminNotes_LogsEveryReadOncePerWindow(t *testing.T) {
	h, notes, log := adminNotesFixture(t)
	notes.Notes["pub"] = targetNote("pub", model.NoteVisibilityPublic)

	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	bodies := []string{
		`{"userId":"target"}`,
		`{"userId":"target","untilId":"` + idGen.Generate(time.Now().Add(time.Hour)) + `"}`,
		`{"userId":"target","sinceId":"0000000000000000"}`,
		`{"userId":"target","untilDate":9999999999999}`,
		`{"userId":"target","sinceDate":1}`,
	}
	for _, body := range bodies {
		rec := postStub(h.AdminNotes, body, moderatorViewer)
		require.Equal(t, http.StatusOK, rec.Code, body)
	}
	require.Len(t, log.entries, len(bodies))
	host := "remote.example"
	for _, e := range log.entries {
		assert.Equal(t, "mod", e.moderatorID)
		assert.Equal(t, moderationlog.LogViewUserNotes, e.logType)
		assert.Equal(t, map[string]any{"userId": "target", "userUsername": "target", "userHost": &host}, e.info)
		assert.Equal(t, "target", e.targetUserID)
		assert.Equal(t, 10*time.Minute, e.window)
	}
}

func TestAdminNotes_NoSuchUser(t *testing.T) {
	h, _, log := adminNotesFixture(t)
	rec := postStub(h.AdminNotes, `{"userId":"missing"}`, moderatorViewer)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "ddbb89c8-b6de-446c-a741-86bcb6e2d30f")
	assert.Empty(t, log.entries)
}

type brokenUserLookupRepo struct {
	*testutil.MockUserRepository
}

func (brokenUserLookupRepo) FindByID(string) (*model.User, error) {
	return nil, errors.New("connection reset")
}

// A database error reading the user is a 500, not NO_SUCH_USER (#2799).
func TestAdminNotes_UserLookupErrorIs500(t *testing.T) {
	h, _, log := adminNotesFixture(t)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	h.userService = coreuser.NewService(brokenUserLookupRepo{testutil.NewMockUserRepository()}, h.noteRepo, testutil.NewMockUserNotePiningRepository(), idGen, nil)

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Empty(t, log.entries)
}

func TestAdminNotes_RejectsRepliesWithFiles(t *testing.T) {
	h, _, log := adminNotesFixture(t)
	rec := postStub(h.AdminNotes, `{"userId":"target","withReplies":true,"withFiles":true}`, moderatorViewer)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "BOTH_WITH_REPLIES_AND_WITH_FILES")
	assert.Empty(t, log.entries)
}

// A renote of a third party's followers-only note is listed with the embed
// blanked, so the investigation does not show what the moderator cannot see.
func TestAdminNotes_HidesEmbedsTheModeratorCannotSee(t *testing.T) {
	h, notes, _ := adminNotesFixture(t)
	h.noteHider = notehide.NewHider(testutil.NewMockFollowingRepository(), nil)
	secretText := "followers only text"
	other := &model.User{ID: "other", Username: "other", AvatarDecorations: datatypes.JSON([]byte("[]"))}
	secret := &model.Note{ID: "secret", UserID: "other", User: other, Visibility: model.NoteVisibilityFollowers, Text: &secretText}
	quoteText := "quote"
	quote := targetNote("quote", model.NoteVisibilityPublic)
	quote.Text = &quoteText
	quote.RenoteID = &secret.ID
	quote.Renote = secret
	notes.Notes["quote"] = quote

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	var out []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Len(t, out, 1)
	embed, ok := out[0]["renote"].(map[string]any)
	require.True(t, ok, "the renote embed is present")
	assert.Equal(t, true, embed["isHidden"])
	assert.NotContains(t, rec.Body.String(), secretText)
}

// Pure renotes are listed by default, as in users/notes, and left out with
// withRenotes: false.
func TestAdminNotes_RenotesByDefault(t *testing.T) {
	h, notes, _ := adminNotesFixture(t)
	notes.Notes["pub"] = targetNote("pub", model.NoteVisibilityPublic)
	other := "other-note"
	renote := targetNote("renote", model.NoteVisibilityPublic)
	renote.RenoteID = &other
	notes.Notes["renote"] = renote

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, map[string]bool{"pub": true, "renote": true}, idSetOf(t, rec.Body.Bytes()))

	rec = postStub(h.AdminNotes, `{"userId":"target","withRenotes":false}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, map[string]bool{"pub": true}, idSetOf(t, rec.Body.Bytes()))
}

// An old note the user hid with "make notes hidden before" is shown to the
// moderator, so the setting cannot be used to avoid the investigation (#3424).
func TestAdminNotes_IgnoresMakeNotesHiddenBefore(t *testing.T) {
	h, notes, _ := adminNotesFixture(t)
	h.noteHider = notehide.NewHider(testutil.NewMockFollowingRepository(), nil)
	hour := -3600
	author := &model.User{ID: "target", Username: "target", MakeNotesHiddenBefore: &hour, AvatarDecorations: datatypes.JSON([]byte("[]"))}
	text := "old public text"
	old := targetNote("aaaaaaaaaa", model.NoteVisibilityPublic)
	old.User = author
	old.Text = &text
	notes.Notes[old.ID] = old

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), text)
}

// filteredListingFails fails ListByUserIDFiltered, so a handler that reads
// through it instead of ListByUserIDForInvestigation answers 500.
type filteredListingFails struct {
	*testutil.MockNoteRepository
}

func (filteredListingFails) ListByUserIDFiltered(string, string, string, string, int, bool, bool, bool, bool) ([]*model.Note, error) {
	return nil, errors.New("users/notes listing used")
}

// The investigation reads through ListByUserIDForInvestigation, which keeps
// replies to suspended users and notes in sensitive channels (the real query
// is tested in internal/repository).
func TestAdminNotes_UsesTheInvestigationListing(t *testing.T) {
	h, notes, _ := adminNotesFixture(t)
	notes.Notes["pub"] = targetNote("pub", model.NoteVisibilityPublic)
	h.noteRepo = filteredListingFails{notes}

	rec := postStub(h.AdminNotes, `{"userId":"target"}`, moderatorViewer)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, map[string]bool{"pub": true}, idSetOf(t, rec.Body.Bytes()))
}
