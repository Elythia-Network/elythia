package i

import (
	"errors"
	"net/http"
	"testing"

	coreuser "github.com/elythia-network/elythia/internal/core/user"
	"github.com/elythia-network/elythia/internal/misc/id"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
)

func TestUpdateEmail_WrongPassword(t *testing.T) {
	h, repo := newExtraHandler(t)
	pwd := hashPassword("secret")
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Password: &pwd}
	// upstream Misskey TS は ApiError(meta.errors.incorrectPassword) を
	// framework が 400 (= client error) に変換 (#885)。drop-in 互換のため
	// mk-go も 400 に揃える (旧 mk-go は 403)。
	assert.Equal(t, http.StatusBadRequest, postExtra(h.UpdateEmail, `{"password":"wrong"}`, stubUser).Code)
}

func TestUpdateEmail_ClearEmail(t *testing.T) {
	h, repo := newExtraHandler(t)
	pwd := hashPassword("secret")
	email := "old@example.com"
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Password: &pwd, Email: &email}
	// email を null にセットしてクリア
	rec := postExtra(h.UpdateEmail, `{"password":"secret","email":null}`, stubUser)
	assert.Equal(t, http.StatusOK, rec.Code)
}

// #1546: email=null かつ emailRequiredForSignup なら EMAIL_REQUIRED (324c7a88)。
func TestUpdateEmail_ClearEmailRequired(t *testing.T) {
	h, repo := newExtraHandler(t)
	pwd := hashPassword("secret")
	email := "old@example.com"
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Password: &pwd, Email: &email}
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x", EmailRequiredForSignup: true}
	h.SetMetaRepo(metaRepo)

	rec := postExtra(h.UpdateEmail, `{"password":"secret","email":null}`, stubUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "EMAIL_REQUIRED")
	assert.Contains(t, rec.Body.String(), "324c7a88-59f2-492f-903f-89134f93e47e")
}

func TestUpdateEmail_SetNewEmail(t *testing.T) {
	h, repo := newExtraHandler(t)
	pwd := hashPassword("secret")
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Password: &pwd}
	rec := postExtra(h.UpdateEmail, `{"password":"secret","email":"new@example.com"}`, stubUser)
	assert.Equal(t, http.StatusOK, rec.Code)
	// emailVerifyCode が生成されている
	p := repo.Profiles["u1"]
	assert.NotNil(t, p.EmailVerifyCode)
}

func TestUpdateEmail_NoProfile(t *testing.T) {
	h, _ := newExtraHandler(t)
	// profile がない → 500
	assert.Equal(t, http.StatusInternalServerError, postExtra(h.UpdateEmail, `{"password":"x"}`, stubUser).Code)
}

// TOTP gate (upstream drop-in 互換): 2FA 有効ユーザが token 無しで
// update-email を呼ぶと 403 INVALID_TOKEN で refuse される。email 乗っ取り
// から password reset → account takeover の連鎖を防ぐ最重要 gate の 1 つ。
func TestUpdateEmail_With2FA_RequiresToken(t *testing.T) {
	h, repo := newExtraHandler(t)
	pwd := hashPassword("secret")
	repo.Profiles["u1"] = &model.UserProfile{
		UserID:                "u1",
		Password:              &pwd,
		TwoFactorEnabled:      true,
		TwoFactorBackupSecret: model.StringArray{"backup1", "backup2"},
	}
	rec := postExtra(h.UpdateEmail, `{"password":"secret","email":"attacker@example.com"}`, stubUser)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_TOKEN")
}

// 2FA 有効でも valid token (backup code) を渡せば成功する。
func TestUpdateEmail_With2FA_AcceptsBackupCode(t *testing.T) {
	h, repo := newExtraHandler(t)
	pwd := hashPassword("secret")
	repo.Profiles["u1"] = &model.UserProfile{
		UserID:                "u1",
		Password:              &pwd,
		TwoFactorEnabled:      true,
		TwoFactorBackupSecret: model.StringArray{"backup1", "backup2"},
	}
	rec := postExtra(h.UpdateEmail, `{"password":"secret","email":"new@example.com","token":"backup1"}`, stubUser)
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestVerifyEmail_InvalidCode(t *testing.T) {
	h, _ := newExtraHandler(t)
	rec := postExtra(h.VerifyEmail, `{"code":"nonexistent"}`, stubUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestVerifyEmail_MissingCodeRejected(t *testing.T) {
	h, _ := newExtraHandler(t)
	rec := postExtra(h.VerifyEmail, `{}`, stubUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// 本家の paramDef は code を required の string とするだけなので、空文字は該当する
// コードが無いものとして NO_SUCH_CODE にする。空のコードを持つ profile があっても
// 当てない (#3845)。
func TestVerifyEmail_EmptyCodeIsNoSuchCode(t *testing.T) {
	h, repo := newExtraHandler(t)
	empty := ""
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", EmailVerifyCode: &empty}
	rec := postExtra(h.VerifyEmail, `{"code":""}`, stubUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "NO_SUCH_CODE")
	assert.False(t, repo.Profiles["u1"].EmailVerified)
}

func TestVerifyEmail_Success(t *testing.T) {
	h, repo := newExtraHandler(t)
	code := "abc"
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", EmailVerifyCode: &code}
	rec := postExtra(h.VerifyEmail, `{"code":"abc"}`, stubUser)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.True(t, repo.Profiles["u1"].EmailVerified)
}

// 確認メールを送った後に別のアカウントが同じアドレスを確認済みにした。
func TestVerifyEmail_AddressConfirmedByAnother(t *testing.T) {
	h, repo := newExtraHandler(t)
	code, email := "abc", "a@example.com"
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Email: &email, EmailVerifyCode: &code}
	repo.Profiles["u2"] = &model.UserProfile{UserID: "u2", Email: &email, EmailVerified: true}
	rec := postExtra(h.VerifyEmail, `{"code":"abc"}`, stubUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "UNAVAILABLE")
	assert.False(t, repo.Profiles["u1"].EmailVerified)
}

// #1551 verify-email 成功時に meUpdated を main stream へ publish する
// (upstream verify-email.ts)。
func TestVerifyEmail_PublishesMeUpdated(t *testing.T) {
	h, repo := newExtraHandler(t)
	user := setupUserWithPassword(repo, "u1", "pass")
	code := "abc"
	repo.Profiles["u1"].EmailVerifyCode = &code
	pub := &stubIMainStreamPublisher{}
	h.SetMainStreamPublisher(pub)

	rec := postExtra(h.VerifyEmail, `{"code":"abc"}`, user)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.True(t, repo.Profiles["u1"].EmailVerified)
	requireMeUpdated(t, pub, "u1")
}

// failingVerifyCodeRepo makes every verify-code lookup look like a database
// failure rather than a missing row.
type failingVerifyCodeRepo struct {
	*testutil.MockUserRepository
	err error
}

func (r *failingVerifyCodeRepo) FindProfileByVerifyCode(string) (*model.UserProfile, error) {
	return nil, r.err
}

// **DB 障害を「そんなコードは無い」にしない** (#2792)。
//
// メール確認は登録フローの最後で、障害を 400 にすると利用者は「リンクが切れた」
// と判断してやり直す。監視でも 5xx が立たない。
func TestVerifyEmail_DBFailureIsNot4xx(t *testing.T) {
	userRepo := &failingVerifyCodeRepo{
		MockUserRepository: testutil.NewMockUserRepository(),
		err:                errors.New("dial tcp 127.0.0.1:5432: connect: connection refused"),
	}
	noteRepo := testutil.NewMockNoteRepository()
	piningRepo := testutil.NewMockUserNotePiningRepository()
	idGen, _ := id.NewGenerator("aidx")
	h := NewHandler(coreuser.NewService(userRepo, noteRepo, piningRepo, idGen, nil), idGen, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	assert.Equal(t, http.StatusInternalServerError,
		postExtra(h.VerifyEmail, `{"code":"abc"}`, stubUser).Code)
}

// failingPageRepo makes every page lookup look like a database failure.
type failingPageRepo struct {
	*testutil.MockPageRepository
	err error
}

func (r *failingPageRepo) FindByID(string) (*model.Page, error) { return nil, r.err }

// **DB 障害を「そんなページは無い」にしない** (#2792)。
//
// i/update の pinnedPageId は所有権を確かめてから設定する。障害を 400 で返すと
// 「ページが消えた」と読めてしまう。
func TestUpdate_PinnedPage_DBFailureIsNot4xx(t *testing.T) {
	h, repo := newExtraHandler(t)
	repo.Profiles[stubUser.ID] = &model.UserProfile{UserID: stubUser.ID}
	h.SetPageRepo(&failingPageRepo{
		MockPageRepository: testutil.NewMockPageRepository(),
		err:                errors.New("dial tcp 127.0.0.1:5432: connect: connection refused"),
	})

	assert.Equal(t, http.StatusInternalServerError,
		postExtra(h.Update, `{"pinnedPageId":"p1"}`, stubUser).Code)
}

// 確認コードは 128 bit (hex 32 文字) にすること。verify-email は認証が無く、コードだけで照合する。
func TestGenerateVerifyCode_Strength(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		code := generateVerifyCode()
		assert.Len(t, code, 32)
		assert.Regexp(t, `^[0-9a-f]{32}$`, code)
		assert.False(t, seen[code], "重複した")
		seen[code] = true
	}
}

type failingConfirmRepo struct {
	*testutil.MockUserRepository
	err error
}

func (r *failingConfirmRepo) ConfirmEmail(string, string) error { return r.err }

// 確認済みにする所の失敗を取り違えない。
func TestVerifyEmail_ConfirmFailures(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		code int
		body string
	}{
		{"database failure", errors.New("db down"), http.StatusInternalServerError, "INTERNAL_ERROR"},
		{"code changed meanwhile", testutil.ErrNotFound, http.StatusBadRequest, "NO_SUCH_CODE"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &failingConfirmRepo{MockUserRepository: testutil.NewMockUserRepository(), err: tt.err}
			code := "abc"
			repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", EmailVerifyCode: &code}
			idGen, _ := id.NewGenerator("aidx")
			h := NewHandler(coreuser.NewService(repo, testutil.NewMockNoteRepository(), testutil.NewMockUserNotePiningRepository(), idGen, nil), idGen, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			rec := postExtra(h.VerifyEmail, `{"code":"abc"}`, stubUser)
			assert.Equal(t, tt.code, rec.Code)
			assert.Contains(t, rec.Body.String(), tt.body)
		})
	}
}

// 使われているアドレスは、外の検証サービスへ問い合わせずに断る (#4584)。
func TestUpdateEmail_RejectsAUsedAddressBeforeAskingOutside(t *testing.T) {
	h, repo := newExtraHandler(t)
	h.SetUserRepo(repo)
	key := "k"
	metaRepo := testutil.NewMockMetaRepository()
	metaRepo.Meta = &model.Meta{ID: "x", EnableVerifymailAPI: true, VerifymailAuthKey: &key}
	h.SetMetaRepo(metaRepo)
	outside := &countingRoundTripper{}
	h.SetEmailValidationClient(&http.Client{Transport: outside})
	pwd, addr := hashPassword("secret"), "dup@example.com"
	repo.Profiles["u1"] = &model.UserProfile{UserID: "u1", Password: &pwd}
	repo.Profiles["u2"] = &model.UserProfile{UserID: "u2", Email: &addr, EmailVerified: true}

	// 形の誤りは、DB も引かずに断る。
	repo.EmailInUseErr = errors.New("the address must not be looked up")
	rec := postExtra(h.UpdateEmail, `{"password":"secret","email":"not-an-address"}`, stubUser)
	assert.Contains(t, rec.Body.String(), "UNAVAILABLE")
	repo.EmailInUseErr = nil

	rec = postExtra(h.UpdateEmail, `{"password":"secret","email":"dup@example.com"}`, stubUser)
	assert.Contains(t, rec.Body.String(), "UNAVAILABLE")
	assert.Zero(t, outside.n.Load())
	rec = postExtra(h.UpdateEmail, `{"password":"secret","email":"free@example.com"}`, stubUser)
	assert.Contains(t, rec.Body.String(), "UNAVAILABLE")
	assert.EqualValues(t, 1, outside.n.Load())
}
