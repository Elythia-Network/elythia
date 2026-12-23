package i

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	coreuser "github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// /api/i answers 500 when the profile read fails, instead of a `$i` without
// the profile. A missing row still answers 200 (#4523).
func TestMe_ProfileReadErrorIs500(t *testing.T) {
	t.Run("read error", func(t *testing.T) {
		h, repo, _, _ := newTestHandler(t)
		user := newProfileUser(repo)
		repo.FindProfileErr = errors.New("connection reset")
		rec := post(h.Me, `{}`, user)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
	t.Run("missing row", func(t *testing.T) {
		h, repo, _, _ := newTestHandler(t)
		user := newProfileUser(repo)
		delete(repo.Profiles, "user1")
		rec := post(h.Me, `{}`, user)
		assert.Equal(t, http.StatusOK, rec.Code)
	})
}

// profileReadFailsAfterUpdate fails profile reads once the profile has been
// written, so i/update gets past its own checks and fails only the reload.
type profileReadFailsAfterUpdate struct {
	*testutil.MockUserRepository
	updated bool
	// written records the profile columns written, since the mock does not
	// store every column.
	written []string
}

func (r *profileReadFailsAfterUpdate) UpdateProfile(userID string, fields map[string]any) error {
	r.updated = true
	for k := range fields {
		r.written = append(r.written, k)
	}
	return r.MockUserRepository.UpdateProfile(userID, fields)
}

func (r *profileReadFailsAfterUpdate) FindProfileByUserID(userID string) (*model.UserProfile, error) {
	if r.updated {
		return nil, errors.New("connection reset")
	}
	return r.MockUserRepository.FindProfileByUserID(userID)
}

// i/update answers 500 when the profile cannot be read back after the update,
// instead of a `$i` without the profile (#4523). The update itself is kept.
func TestUpdate_ProfileReloadErrorIs500(t *testing.T) {
	mock := testutil.NewMockUserRepository()
	user := newProfileUser(mock)
	repo := &profileReadFailsAfterUpdate{MockUserRepository: mock}
	idGen, _ := id.NewGenerator("aidx")
	svc := coreuser.NewService(repo, testutil.NewMockNoteRepository(), testutil.NewMockUserNotePiningRepository(), idGen, nil)
	h := NewHandler(svc, idGen, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := post(h.Update, `{"description":"hello"}`, user)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	require.True(t, repo.updated, "更新までは進むこと")
	require.NotNil(t, mock.Profiles["user1"].Description)
	assert.Equal(t, "hello", *mock.Profiles["user1"].Description)
}

// meUpdated from the api package is not published when the profile read fails
// (#4523). The frontend merges it into `$i`.
func TestPublishMeUpdated_SkipsOnProfileReadError(t *testing.T) {
	h, repo := newExtraHandler(t)
	setupUserWithPassword(repo, "u1", "pass")
	pub := &stubIMainStreamPublisher{}
	h.SetMainStreamPublisher(pub)
	repo.FindProfileErr = errors.New("connection reset")

	h.PublishMeUpdated("u1")
	assert.Empty(t, pub.calls)
}

// When the profile cannot be read back, i/update leaves verifiedLinks alone:
// it has no fields to verify again, so clearing them would keep them empty
// until the next save (#4523).
func TestUpdate_ProfileReloadErrorKeepsVerifiedLinks(t *testing.T) {
	mock := testutil.NewMockUserRepository()
	user := newProfileUser(mock)
	repo := &profileReadFailsAfterUpdate{MockUserRepository: mock}
	idGen, _ := id.NewGenerator("aidx")
	svc := coreuser.NewService(repo, testutil.NewMockNoteRepository(), testutil.NewMockUserNotePiningRepository(), idGen, nil)
	h := NewHandler(svc, idGen, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	h.SetVerifyLinkClient(srv.Client())
	h.SetServerURL("https://local.example")

	rec := post(h.Update, `{"description":"hello"}`, user)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, repo.written, "description", "更新までは進むこと")
	assert.NotContains(t, repo.written, "verifiedLinks")
}
