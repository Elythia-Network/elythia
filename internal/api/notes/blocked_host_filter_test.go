package notes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blocked-host filter (セキュリティ監査 2026-09-21)
//
// list のメンバーは利用者が自由に編集できるので、`blockedHosts` に入れた後も
// リストに残っている相手のノートが `notes/user-list-timeline` から出続けて
// いた。`ListByUserList` の SQL push-down には blocked-host が入っていない。

// newUserListTimelineHandler builds a handler whose ListByUserList returns rows
// verbatim (the bare mock panics on the muting subquery, see
// TestUserListTimeline_Success).
func newUserListTimelineHandler(t *testing.T, rows []*model.Note) *Handler {
	t.Helper()
	noteRepo := &userListNotesRepo{MockNoteRepository: testutil.NewMockNoteRepository(), rows: rows}
	idGen, _ := id.NewGenerator("aidx")
	querySvc := corenote.NewQueryService(noteRepo, testutil.NewMockFollowingRepository())
	h := newHandlerNilDeps(noteRepo,
		corenote.NewCreateService(noteRepo, testutil.NewMockPollRepository(), idGen, nil, nil, nil, nil, nil, nil, nil),
		corenote.NewDeleteService(noteRepo), querySvc, nil, nil, nil, nil, idGen)
	listRepo := testutil.NewMockUserListRepository()
	listRepo.Lists["l1"] = &model.UserList{ID: "l1", UserID: "u1", Name: "my list"}
	h.SetUserListRepo(listRepo)
	return h
}

func userListBlockedHostRows() []*model.Note {
	bad, good := "bad.example", "good.example"
	return []*model.Note{
		{ID: "n_bad", UserID: "m_bad", Visibility: "public", UserHost: &bad, User: &model.User{ID: "m_bad", Host: &bad}},
		{ID: "n_ok", UserID: "m_ok", Visibility: "public", UserHost: &good, User: &model.User{ID: "m_ok", Host: &good}},
	}
}

func TestUserListTimeline_DropsBlockedHostNotes(t *testing.T) {
	h := newUserListTimelineHandler(t, userListBlockedHostRows())
	meta := testutil.NewMockMetaRepository()
	meta.Meta = &model.Meta{ID: "x", BlockedHosts: []string{"bad.example"}}
	h.metaRepo = meta

	rec := postExtra(h.UserListTimeline, `{"listId":"l1"}`, &model.User{ID: "u1"})
	require.Equal(t, http.StatusOK, rec.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	ids := map[string]bool{}
	for _, n := range resp {
		ids[n["id"].(string)] = true
	}
	assert.False(t, ids["n_bad"], "ブロック済みインスタンスのノートが user-list-timeline に出ている")
	assert.True(t, ids["n_ok"], "ブロックしていない相手のノートは残ること")
}

// **meta が読めないときは 500 に倒す** (#1544 と同じ fail-closed)。
func TestUserListTimeline_BlockedHostFetchErrorIsFatal(t *testing.T) {
	h := newUserListTimelineHandler(t, userListBlockedHostRows())
	meta := testutil.NewMockMetaRepository()
	meta.FetchErr = assert.AnError
	h.metaRepo = meta

	rec := postExtra(h.UserListTimeline, `{"listId":"l1"}`, &model.User{ID: "u1"})
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// The public list drops notes involving a blocked host and reads on, so the
// page does not come back empty while older notes remain.
func TestBulkShow_ListDropsBlockedHosts(t *testing.T) {
	bad := "sub.bad.example"
	for _, tt := range []struct {
		name string
		set  func(*model.Note)
	}{
		{"author", func(n *model.Note) { n.UserHost = &bad }},
		{"reply target", func(n *model.Note) { n.ReplyUserHost = &bad }},
		{"renote target", func(n *model.Note) { n.RenoteUserHost = &bad }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			meta := testutil.NewMockMetaRepository()
			meta.Meta = &model.Meta{ID: "x", BlockedHosts: []string{"bad.example"}}
			h.metaRepo = meta
			for _, id := range []string{"n1", "n2", "n3"} {
				seedPublicNote(repo, id)
			}
			for _, id := range []string{"n4", "n5", "n6"} {
				tt.set(seedPublicNote(repo, id))
			}

			for _, page := range []struct {
				body string
				want []string
			}{
				{`{"limit":2}`, []string{"n3", "n2"}},
				{`{"limit":2,"untilId":"n2"}`, []string{"n1"}},
				{`{"limit":2,"sinceId":"n2"}`, []string{"n3"}},
			} {
				c, rec := newJSONRequest(t, "/api/notes", page.body)
				require.NoError(t, h.BulkShow(c))
				require.Equal(t, http.StatusOK, rec.Code)
				assert.Equal(t, page.want, responseIDs(t, rec.Body.Bytes()), page.body)
			}
		})
	}
}

// A whole run of blocked pages must not turn into an endless read.
func TestBulkShow_ListStopsAfterMaxRefills(t *testing.T) {
	h, repo := newTestHandler(t)
	meta := testutil.NewMockMetaRepository()
	meta.Meta = &model.Meta{ID: "x", BlockedHosts: []string{"bad.example"}}
	h.metaRepo = meta
	bad := "bad.example"
	seedPublicNote(repo, "n0")
	for i := range maxSearchRefills + 1 {
		seedPublicNote(repo, fmt.Sprintf("n%d", i+1)).UserHost = &bad
	}
	c, rec := newJSONRequest(t, "/api/notes", `{"limit":1}`)
	require.NoError(t, h.BulkShow(c))
	assert.Empty(t, responseIDs(t, rec.Body.Bytes()))
}

// failingAfterFirstPage serves one page of the public list, then fails.
type failingAfterFirstPage struct {
	repository.NoteRepository
	calls int
}

func (r *failingAfterFirstPage) ListPublicNotes(f model.PublicNotesFilter, limit int, sinceID, untilID string) ([]*model.Note, error) {
	r.calls++
	if r.calls > 1 {
		return nil, assert.AnError
	}
	return r.NoteRepository.ListPublicNotes(f, limit, sinceID, untilID)
}

// A failure while reading on keeps what was already found: an empty page would
// tell the client that the list ends here.
func TestBulkShow_ListKeepsNotesWhenARefillFails(t *testing.T) {
	h, repo := newTestHandler(t)
	meta := testutil.NewMockMetaRepository()
	meta.Meta = &model.Meta{ID: "x", BlockedHosts: []string{"bad.example"}}
	h.metaRepo = meta
	bad := "bad.example"
	seedPublicNote(repo, "n1")
	seedPublicNote(repo, "n2").UserHost = &bad
	seedPublicNote(repo, "n3")
	failing := &failingAfterFirstPage{NoteRepository: h.noteRepo}
	h.noteRepo = failing
	c, rec := newJSONRequest(t, "/api/notes", `{"limit":2}`)
	require.NoError(t, h.BulkShow(c))
	assert.Equal(t, []string{"n3"}, responseIDs(t, rec.Body.Bytes()))
	assert.Equal(t, 2, failing.calls)
}

func TestBulkShow_ListFailsClosedWithoutMeta(t *testing.T) {
	h, repo := newTestHandler(t)
	seedPublicNote(repo, "n1")
	meta := testutil.NewMockMetaRepository()
	meta.FetchErr = assert.AnError
	h.metaRepo = meta
	c, rec := newJSONRequest(t, "/api/notes", `{}`)
	require.NoError(t, h.BulkShow(c))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}
