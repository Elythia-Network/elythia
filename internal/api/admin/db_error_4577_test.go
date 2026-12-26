package admin_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	apiadmin "github.com/elythia-network/elythia/internal/api/admin"
	"github.com/elythia-network/elythia/internal/core/role"
	"github.com/elythia-network/elythia/internal/core/signup"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// updateFailUserRepo fails UpdateUser like a database outage.
type updateFailUserRepo struct {
	*testutil.MockUserRepository
}

func (updateFailUserRepo) UpdateUser(string, map[string]any) error { return errDB4577 }

func handlerWithFailingUserUpdate(t *testing.T) (*apiadmin.Handler, *testutil.MockUserRepository) {
	t.Helper()
	users := testutil.NewMockUserRepository()
	userRepo := updateFailUserRepo{users}
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x"}
	roleRepo := testutil.NewMockRoleRepository()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	return apiadmin.NewHandler(
		signup.NewService(userRepo, metaRepo, idGen, nil, nil, nil),
		role.NewService(roleRepo, testutil.NewMockRoleAssignmentRepository(roleRepo), metaRepo, idGen),
		metaRepo, userRepo, idGen, nil, nil, nil, nil, nil, nil, nil, nil, nil), users
}

type brokenEmojiRepo struct {
	*testutil.MockEmojiRepository
	findErr, deleteErr error
}

func (r *brokenEmojiRepo) FindByID(id string) (*model.Emoji, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	return r.MockEmojiRepository.FindByID(id)
}

func (r *brokenEmojiRepo) Delete(id string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	return r.MockEmojiRepository.Delete(id)
}

// admin/emoji/update and delete must not answer a database failure with
// NO_SUCH_EMOJI (#4577).
func TestEmoji_DBFailureIs500(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	base := testutil.NewMockEmojiRepository()
	require.NoError(t, base.Create(&model.Emoji{ID: "e1", Name: "blob"}))

	h.SetEmojiRepo(&brokenEmojiRepo{MockEmojiRepository: base, findErr: errDB4577})
	rec := doPost(h.EmojiUpdate, `{"id":"e1","category":"c"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())

	h.SetEmojiRepo(&brokenEmojiRepo{MockEmojiRepository: base, deleteErr: errDB4577})
	rec = doPost(h.EmojiDelete, `{"id":"e1"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())

	h.SetEmojiRepo(base)
	for name, code := range map[string]int{
		"update": doPost(h.EmojiUpdate, `{"id":"missing","category":"c"}`, adminUser).Code,
		"delete": doPost(h.EmojiDelete, `{"id":"missing"}`, adminUser).Code,
	} {
		assert.Equal(t, http.StatusBadRequest, code, name)
	}
}

type brokenDecorationRepo struct {
	*testutil.MockAvatarDecorationRepository
	findErr, deleteErr error
}

func (r *brokenDecorationRepo) FindByID(id string) (*model.AvatarDecoration, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	return r.MockAvatarDecorationRepository.FindByID(id)
}

func (r *brokenDecorationRepo) Delete(id string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	return r.MockAvatarDecorationRepository.Delete(id)
}

type brokenRecipientRepo struct {
	*testutil.MockAbuseReportNotificationRecipientRepository
	findErr, deleteErr error
}

func (r *brokenRecipientRepo) FindByID(id string) (*model.AbuseReportNotificationRecipient, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	return r.MockAbuseReportNotificationRecipientRepository.FindByID(id)
}

func (r *brokenRecipientRepo) Delete(id string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	return r.MockAbuseReportNotificationRecipientRepository.Delete(id)
}

// A delete that failed, or whose row could not be read for the moderation log,
// must not answer 204 (#4577). Missing rows and ids no row can have stay 204.
func TestAdminDelete_DBFailureIs500(t *testing.T) {
	for _, tt := range []struct {
		name               string
		findErr, deleteErr error
		id                 string
		want               int
	}{
		{name: "lookup failure", findErr: errDB4577, id: "x1", want: http.StatusInternalServerError},
		{name: "delete failure", deleteErr: errDB4577, id: "x1", want: http.StatusInternalServerError},
		{name: "missing row", id: "missing", want: http.StatusNoContent},
		// 引けばPostgreSQLが値を断る。引かずに「行が無い」と同じに扱う。
		{name: "unstorable id", deleteErr: errDB4577, id: `a\u0000b`, want: http.StatusNoContent},
	} {
		body := `{"id":"` + tt.id + `"}`
		t.Run("avatar-decorations/"+tt.name, func(t *testing.T) {
			h, base := setupAvatarDecorationHandler(t, &model.AvatarDecoration{ID: "x1", Name: "d"})
			h.SetAvatarDecorationRepo(&brokenDecorationRepo{base, tt.findErr, tt.deleteErr})
			rec := doPost(h.AvatarDecorationsDelete, body, adminUser)
			assert.Equal(t, tt.want, rec.Code, rec.Body.String())
			_, err := base.FindByID("x1")
			assert.NoError(t, err, "the row must stay")
		})
		t.Run("notification-recipient/"+tt.name, func(t *testing.T) {
			h, base := setupAbuseRecipientHandler(t, &model.AbuseReportNotificationRecipient{ID: "x1", Name: "r"})
			h.SetRecipientRepo(&brokenRecipientRepo{base, tt.findErr, tt.deleteErr})
			rec := doPost(h.AbuseReportNotificationRecipientDelete, body, adminUser)
			assert.Equal(t, tt.want, rec.Code, rec.Body.String())
			_, err := base.FindByID("x1")
			assert.NoError(t, err, "the row must stay")
		})
	}
}

// failingNthTicketRepo fails the nth Create and every later one.
type failingNthTicketRepo struct {
	*testutil.MockRegistrationTicketRepository
	failFrom, calls int
}

func (r *failingNthTicketRepo) Create(t *model.RegistrationTicket) error {
	r.calls++
	if r.calls >= r.failFrom {
		return errDB4577
	}
	return r.MockRegistrationTicketRepository.Create(t)
}

// admin/invite/create must not answer 200 with fewer codes than asked for
// (#4577). The codes already created stay usable, so they are still logged.
func TestInviteCreate_DBFailureIs500(t *testing.T) {
	for _, tt := range []struct {
		name     string
		failFrom int
		wantLogs int
	}{
		{"first fails", 1, 0},
		{"second fails", 2, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, base := setupInviteHandler(t)
			repo := &failingNthTicketRepo{MockRegistrationTicketRepository: base, failFrom: tt.failFrom}
			h.SetInviteRepo(repo)
			logs := attachModLog(t, h)

			rec := doPost(h.InviteCreate, `{"count":3}`, adminUser)
			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			assert.Equal(t, tt.failFrom, repo.calls, "stops at the first failure")
			if tt.wantLogs == 0 {
				assert.Never(t, func() bool { return len(logs.Snapshot()) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
				return
			}
			assert.Eventually(t, func() bool { return len(logs.Snapshot()) == tt.wantLogs }, 2*time.Second, 5*time.Millisecond)
		})
	}
}

// admin/drive/show-file by url must not answer a database failure with
// NO_SUCH_FILE (#4577). A url no row can have is still NO_SUCH_FILE.
func TestDriveShowFile_ByURLDBFailureIs500(t *testing.T) {
	if integrationDB == nil {
		t.Skip("PostgreSQL unavailable")
	}
	h, _ := setupDriveFileHandler(t)

	h.SetAdminDB(integrationDB)
	for _, url := range []string{"https://remote.example/missing-4577.png", `https://remote.example/a\u0000b`} {
		rec := doPost(h.DriveShowFile, `{"url":"`+url+`"}`, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, url)
		assert.Contains(t, rec.Body.String(), "NO_SUCH_FILE", url)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.SetAdminDB(integrationDB.WithContext(ctx))
	rec := doPost(h.DriveShowFile, `{"url":"https://remote.example/missing-4577.png"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}

// admin/unset-user-avatar and unset-user-banner must not answer 204 when the
// image is still set or the user could not be read (#4577).
func TestUnsetUserImage_DBFailureIs500(t *testing.T) {
	file := "f1"
	seed := func(users *testutil.MockUserRepository) {
		users.Users["u1"] = &model.User{ID: "u1", Username: "alice", AvatarID: &file, BannerID: &file}
	}
	run := func(h *apiadmin.Handler, userID string) map[string]int {
		body := `{"userId":"` + userID + `"}`
		return map[string]int{
			"avatar": doPost(h.UnsetUserAvatar, body, adminUser).Code,
			"banner": doPost(h.UnsetUserBanner, body, adminUser).Code,
		}
	}

	t.Run("lookup failure", func(t *testing.T) {
		h, users, _, _ := newTestHandler(t)
		seed(users)
		users.FindErr = errDB4577
		for name, code := range run(h, "u1") {
			assert.Equal(t, http.StatusInternalServerError, code, name)
		}
	})
	t.Run("update failure", func(t *testing.T) {
		h, users := handlerWithFailingUserUpdate(t)
		seed(users)
		for name, code := range run(h, "u1") {
			assert.Equal(t, http.StatusInternalServerError, code, name)
		}
	})
	t.Run("missing user stays 204", func(t *testing.T) {
		h, _, _, _ := newTestHandler(t)
		for name, code := range run(h, "ghost") {
			assert.Equal(t, http.StatusNoContent, code, name)
		}
	})
}
