package notes

import (
	"errors"
	"net/http"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// gateNoteRepo counts the note reads made by the handler itself. The services
// keep the wrapped mock, so their own reads are not counted.
type gateNoteRepo struct {
	*testutil.MockNoteRepository
	calls int
}

func (r *gateNoteRepo) FindByID(id string) (*model.Note, error) {
	r.calls++
	return r.MockNoteRepository.FindByID(id)
}

type gatedAction struct {
	name, path, body string
	handler          func(*Handler) func(*echo.Context) error
	setup            func(t *testing.T) (*Handler, *testutil.MockNoteRepository)
}

func gatedActions() []gatedAction {
	reactions := func(t *testing.T) (*Handler, *testutil.MockNoteRepository) {
		h, notes, _ := newReactionHandler(t)
		seedReactionNote(notes, "n1", "public")
		return h, notes
	}
	polls := func(t *testing.T) (*Handler, *testutil.MockNoteRepository) {
		h, notes, polls := newPollsHandler(t)
		seedPollNote(notes, polls, model.NoteVisibilityPublic, nil)
		return h, notes
	}
	return []gatedAction{
		{"react", "/api/notes/reactions/create", `{"noteId":"n1","reaction":"👍"}`,
			func(h *Handler) func(*echo.Context) error { return h.ReactionsCreate }, reactions},
		{"unreact", "/api/notes/reactions/delete", `{"noteId":"n1"}`,
			func(h *Handler) func(*echo.Context) error { return h.ReactionsDelete }, reactions},
		{"vote", "/api/notes/polls/vote", `{"noteId":"n1","choice":0}`,
			func(h *Handler) func(*echo.Context) error { return h.PollsVote }, polls},
	}
}

// 連合できるアカウントの操作では、連合の可否を見るためにノートを読まない (#4587)。
// できないアカウントのときだけ読み、リモートのノートなら断る。
func TestRemoteActionGate_ReadsTheNoteOnlyForLocalOnlyAccounts(t *testing.T) {
	remote := "remote.example"
	for _, a := range gatedActions() {
		for _, tc := range []struct {
			available bool
			host      *string
			reads     int
			rejected  bool
		}{
			{true, nil, 0, false},
			{true, &remote, 0, false},
			{false, nil, 1, false},
			{false, &remote, 1, true},
		} {
			h, notes := a.setup(t)
			notes.Notes["n1"].UserHost = tc.host
			repo := &gateNoteRepo{MockNoteRepository: notes}
			h.noteRepo = repo
			h.SetLocalFederationObserver(&localFederationActionObserver{available: tc.available})
			c, rec := newJSONRequest(t, a.path, a.body)
			setAuthUser(c, &model.User{ID: "local"})
			require.NoError(t, a.handler(h)(c))
			assert.Equal(t, tc.reads, repo.calls, "%s %+v", a.name, tc)
			if tc.rejected {
				assert.Contains(t, rec.Body.String(), "FEDERATION_DISABLED", a.name)
			} else {
				assert.NotContains(t, rec.Body.String(), "FEDERATION_DISABLED", a.name)
			}
		}
	}
}

// DBの障害は、どちらのアカウントでも500のまま (無いノートとして返さない)。
func TestRemoteActionGate_DBFailureStays500(t *testing.T) {
	for _, a := range gatedActions() {
		for _, available := range []bool{true, false} {
			h, notes := a.setup(t)
			notes.FindErr = errors.New("db down")
			h.SetLocalFederationObserver(&localFederationActionObserver{available: available})
			c, rec := newJSONRequest(t, a.path, a.body)
			setAuthUser(c, &model.User{ID: "local"})
			require.NoError(t, a.handler(h)(c))
			assert.Equal(t, http.StatusInternalServerError, rec.Code, "%s available=%v", a.name, available)
		}
	}
}
