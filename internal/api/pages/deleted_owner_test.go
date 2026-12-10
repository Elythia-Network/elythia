package pages

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreuser "github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/model"
)

type moderatorSet map[string]bool

func (m moderatorSet) IsModerator(userID string) bool { return m[userID] }

// deletedOwnerSource returns a local owner who deleted their account (#4385).
type deletedOwnerSource struct {
	stubUserSource
	users map[string]*model.User
}

func (s *deletedOwnerSource) ShowByID(id string) (*coreuser.UserWithProfile, error) {
	return &coreuser.UserWithProfile{User: s.users[id]}, nil
}

func (s *deletedOwnerSource) FindManyByIDs(ids []string) ([]*model.User, error) {
	out := make([]*model.User, 0, len(ids))
	for _, id := range ids {
		if u := s.users[id]; u != nil {
			out = append(out, u)
		}
	}
	return out, nil
}

func deletedOwnerFixture(t *testing.T) (*Handler, *stubMainStreamPublisher) {
	t.Helper()
	h, repo, _ := newHandler(t)
	pub := &stubMainStreamPublisher{}
	h.SetMainStreamPublisher(pub)
	h.SetModeratorChecker(moderatorSet{"mod": true})
	h.SetUserSource(&deletedOwnerSource{users: map[string]*model.User{
		"gone":  {ID: "gone", Username: "gone", IsDeleted: true},
		"alive": {ID: "alive", Username: "alive"},
		"alice": {ID: "alice", Username: "alice"},
		"mod":   {ID: "mod", Username: "mod"},
	}})
	repo.Pages["p_gone"] = &model.Page{ID: "p_gone", UserID: "gone", Name: "gone", Visibility: model.PageVisibilityPublic, LikedCount: 1}
	repo.Pages["p_alive"] = &model.Page{ID: "p_alive", UserID: "alive", Name: "alive", Visibility: model.PageVisibilityPublic, LikedCount: 1}
	return h, pub
}

// pages/show hides a page kept after its local owner deleted their account
// from everyone but moderators (#4385).
func TestShow_DeletedLocalOwner(t *testing.T) {
	for _, tt := range []struct {
		name   string
		viewer string
		want   int
	}{
		{"anonymous", "", http.StatusBadRequest},
		{"user", "alice", http.StatusBadRequest},
		{"moderator", "mod", http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := deletedOwnerFixture(t)
			c, rec := newReq(t, `{"pageId":"p_gone"}`)
			if tt.viewer != "" {
				setUser(c, tt.viewer)
			}
			require.NoError(t, h.Show(c))
			assert.Equal(t, tt.want, rec.Code)
			if tt.want != http.StatusOK {
				assert.Contains(t, rec.Body.String(), "222120c0-3ead-4528-811b-b96f233388d7")
			}
		})
	}
}

// Lists drop such a page for every viewer, moderators included.
func TestFeatured_DropsDeletedLocalOwner(t *testing.T) {
	for _, viewer := range []string{"", "mod"} {
		h, _ := deletedOwnerFixture(t)
		c, rec := newReq(t, `{}`)
		if viewer != "" {
			setUser(c, viewer)
		}
		require.NoError(t, h.Featured(c))
		require.Equal(t, http.StatusOK, rec.Code)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r["id"].(string))
		}
		assert.Equal(t, []string{"p_alive"}, ids, "viewer %q", viewer)
	}
}

// Liking such a page answers as for a missing page and writes nothing.
func TestLike_DeletedLocalOwner(t *testing.T) {
	h, _ := deletedOwnerFixture(t)
	c, rec := newReq(t, `{"pageId":"p_gone"}`)
	setUser(c, "mod")
	require.NoError(t, h.Like(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "cc98a8a2-0dc3-4123-b198-62c71df18ed3")
	assert.False(t, h.svc.HasLiked("mod", "p_gone"))

	c, rec = newReq(t, `{"pageId":"p_alive"}`)
	setUser(c, "alice")
	require.NoError(t, h.Like(c))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

// page-push to such a page answers as for a missing page and sends no event.
func TestPagePush_DeletedLocalOwner(t *testing.T) {
	h, pub := deletedOwnerFixture(t)
	c, rec := newReq(t, `{"pageId":"p_gone","event":"click"}`)
	setUser(c, "alice")
	require.NoError(t, h.PagePush(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "4a13ad31-6729-46b4-b9af-e86b265c2e74")
	assert.Empty(t, pub.calls)
}

func TestOwnerDeletedLocally_WithoutUserSource(t *testing.T) {
	h, _, _ := newHandler(t)
	assert.False(t, h.ownerDeletedLocally(&model.Page{UserID: "gone"}))
	assert.False(t, h.ownerDeletedLocally(nil))
}

type failingOwnerSource struct {
	deletedOwnerSource
	err error
}

func (s *failingOwnerSource) ShowByID(string) (*coreuser.UserWithProfile, error) { return nil, s.err }

// A failed owner lookup must not slip past the deleted-owner check: a database
// error is a 500, and only a missing owner row keeps the page without its
// author (#4385).
func TestShow_OwnerLookupFailure(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want int
	}{
		{"database error", errors.New("db down"), http.StatusInternalServerError},
		{"missing owner", coreuser.ErrUserNotFound, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := deletedOwnerFixture(t)
			h.SetUserSource(&failingOwnerSource{err: tt.err})
			c, rec := newReq(t, `{"pageId":"p_gone"}`)
			setUser(c, "alice")
			require.NoError(t, h.Show(c))
			assert.Equal(t, tt.want, rec.Code)
		})
	}
}
