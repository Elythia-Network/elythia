package ap

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errDBDown = errors.New("db down")
)

// A failed user read answers 500 on every user-scoped ActivityPub GET, while
// a missing user (or an ID no row can hold) stays 404 (#4517).
func TestUserScopedGets_DBErrorIsNot404(t *testing.T) {
	type endpoint struct {
		// build returns a handler wired so that only the user lookup decides the
		// status, and the method under test.
		build func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error)
		query string
	}
	plain := func(pick func(*Handler) func(*echo.Context) error) func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error) {
		return func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error) {
			h, users, _, _ := newHandler(t)
			return h, users, pick(h)
		}
	}
	endpoints := map[string]endpoint{
		"user":        {build: plain(func(h *Handler) func(*echo.Context) error { return h.User })},
		"decorations": {build: plain(func(h *Handler) func(*echo.Context) error { return h.Decorations })},
		"featured": {build: func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error) {
			h, users, _, _ := newHandlerWithPining(t)
			return h, users, h.Featured
		}},
		"followers": {build: func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error) {
			h, users, _ := newHandlerWithFollowing(t)
			return h, users, h.Followers
		}},
		"following": {build: func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error) {
			h, users, _ := newHandlerWithFollowing(t)
			return h, users, h.Following
		}},
		"outbox": {build: func(t *testing.T) (*Handler, *testutil.MockUserRepository, func(*echo.Context) error) {
			h, users, _ := newHandlerWithOutbox(t)
			return h, users, h.Outbox
		}, query: "page=true"},
	}
	for name, ep := range endpoints {
		for _, tc := range []struct {
			name   string
			err    error
			status int
		}{
			{"db down", errDBDown, http.StatusInternalServerError},
			{"missing", nil, http.StatusNotFound},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				_, users, handler := ep.build(t)
				users.FindErr = tc.err
				c, rec := newReqQuery(t, "id", "u1", ep.query)
				c.Request().Header.Set(echo.HeaderAccept, "application/activity+json")
				require.NoError(t, handler(c))
				assert.Equal(t, tc.status, rec.Code)
			})
		}
	}
}

func TestUserByAcct_DBErrorIsNot404(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"db down", errDBDown, http.StatusInternalServerError},
		{"missing", testutil.ErrNotFound, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, users, _, _ := newHandler(t)
			users.FindByUsernameLowerFn = func(string, *string) (*model.User, error) { return nil, tc.err }
			c, rec := newAcctReq(t, "application/activity+json", "alice")
			require.NoError(t, h.UserByAcct(c))
			assert.Equal(t, tc.status, rec.Code)
		})
	}
}

// A failed note read answers 500 on /notes/:id and /notes/:id/activity, both
// for the anonymous read and for the read on behalf of a signer (#4517).
func TestNoteGets_DBErrorIsNot404(t *testing.T) {
	for name := range signedFetchEndpoints(newSignedFetchFixture(t).h) {
		for _, tc := range []struct {
			name   string
			err    error
			status int
		}{
			{"db down", errDBDown, http.StatusInternalServerError},
			{"missing", testutil.ErrNotFound, http.StatusNotFound},
		} {
			t.Run(name+"/anonymous read/"+tc.name, func(t *testing.T) {
				f := newSignedFetchFixture(t)
				f.notes.FindErr = tc.err
				assert.Equal(t, tc.status, f.fetch(t, signedFetchEndpoints(f.h)[name], "n-public", false))
			})
			t.Run(name+"/signed read/"+tc.name, func(t *testing.T) {
				f := newSignedFetchFixture(t)
				f.follow(t)
				// 匿名で読んだ1回目は見えない (ErrNoteNotFound) ので、署名した人として
				// 読み直す。その2回目だけを失敗させる。
				f.h.SetFetchSigner(&breakNotesOnAuth{user: f.bob, notes: f.notes, err: tc.err}, stubDeliveryGate{}, apShowSoftwareBlocker{})
				assert.Equal(t, tc.status, f.fetch(t, signedFetchEndpoints(f.h)[name], "n-followers", true))
			})
		}
	}
}

// breakNotesOnAuth authenticates as user and makes every later note read fail.
type breakNotesOnAuth struct {
	user  *model.User
	notes *testutil.MockNoteRepository
	err   error
}

func (b *breakNotesOnAuth) AuthenticateFetch(*http.Request) (*model.User, error) {
	b.notes.FindErr = b.err
	return b.user, nil
}

func apiErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &v))
	return v.Error.Code
}

// ap/show and ap/get do not go on to fetch remotely when the local read fails;
// they answer INTERNAL_ERROR (#4517).
func TestAPShowAndGet_DBErrorIsInternalError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(users *testutil.MockUserRepository, notes *testutil.MockNoteRepository, err error)
		uri   string
		// get is false when the case only applies to ap/show.
		get bool
	}{
		{"local note", func(_ *testutil.MockUserRepository, notes *testutil.MockNoteRepository, err error) {
			notes.FindErr = err
		}, "https://example.com/notes/n1", true},
		{"local user", func(users *testutil.MockUserRepository, _ *testutil.MockNoteRepository, err error) {
			users.FindErr = err
		}, "https://example.com/users/u1", true},
		{"remote note by uri", func(_ *testutil.MockUserRepository, notes *testutil.MockNoteRepository, err error) {
			notes.FindByURIErr = err
		}, "https://remote.example/notes/r1", false},
		{"remote note relations", func(_ *testutil.MockUserRepository, notes *testutil.MockNoteRepository, err error) {
			host, uri := "remote.example", "https://remote.example/notes/r1"
			notes.Notes["r1"] = &model.Note{ID: "r1", URI: &uri, UserHost: &host, UserID: "ru", Visibility: model.NoteVisibilityPublic}
			notes.FindErr = err
		}, "https://remote.example/notes/r1", false},
	} {
		handlers := map[string]func(*Handler) func(*echo.Context) error{
			"show": func(h *Handler) func(*echo.Context) error { return h.APIShow },
		}
		if tc.get {
			handlers["get"] = func(h *Handler) func(*echo.Context) error { return h.APIGet }
		}
		for hname, pick := range handlers {
			t.Run(hname+"/"+tc.name+"/db down", func(t *testing.T) {
				h, users, notes, _ := newHandler(t)
				h.SetNoteRepo(notes)
				tc.setup(users, notes, errDBDown)
				rec := postJSON(pick(h), `{"uri":"`+tc.uri+`"}`)
				assert.Equal(t, http.StatusInternalServerError, rec.Code)
				assert.Equal(t, "INTERNAL_ERROR", apiErrorCode(t, rec.Body.Bytes()))
			})
			t.Run(hname+"/"+tc.name+"/missing", func(t *testing.T) {
				h, users, notes, _ := newHandler(t)
				h.SetNoteRepo(notes)
				tc.setup(users, notes, testutil.ErrNotFound)
				rec := postJSON(pick(h), `{"uri":"`+tc.uri+`"}`)
				assert.Equal(t, http.StatusBadRequest, rec.Code)
				assert.Equal(t, "NO_SUCH_OBJECT", apiErrorCode(t, rec.Body.Bytes()))
			})
		}
	}
}
