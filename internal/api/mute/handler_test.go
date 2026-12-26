package mute

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elythia-network/elythia/internal/api/userrelation"
	coremuting "github.com/elythia-network/elythia/internal/core/muting"
	"github.com/elythia-network/elythia/internal/core/userpack"
	"github.com/elythia-network/elythia/internal/entitycompat/shapetest"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/misc/jsdate"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/server/middleware"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newHandler(t *testing.T) (*Handler, *testutil.MockUserRepository) {
	t.Helper()
	return newHandlerWithExtras(t, nil)
}

// newHandlerWithExtras builds the handler with extras as the detail extras filler.
func newHandlerWithExtras(t *testing.T, extras userpack.DetailExtrasMany) (*Handler, *testutil.MockUserRepository) {
	t.Helper()
	userRepo := testutil.NewMockUserRepository()
	mutingRepo := testutil.NewMockMutingRepository()
	idGen, _ := id.NewGenerator("aidx")
	svc := coremuting.NewService(userRepo, mutingRepo, idGen)
	return NewHandler(svc, userRepo, idGen, nil, extras), userRepo
}

func newReq(t *testing.T, body string) (*echo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	return e.NewContext(req, rec), rec
}

func setUser(c *echo.Context, id string) {
	c.Set(string(middleware.UserContextKey), &model.User{ID: id})
}

func addUser(repo *testutil.MockUserRepository, id string) {
	repo.Users[id] = &model.User{ID: id, Username: id}
}

func TestCreate_Success(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")

	c, rec := newReq(t, `{"userId":"bob"}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

func TestCreate_WithExpiry(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")

	c, rec := newReq(t, `{"userId":"bob","expiresAt":2000000000000}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

func TestCreate_InvalidParam(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestCreate_InvalidJSON(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{invalid`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestCreate_Self(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{"userId":"alice"}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	// 本家と同じ文言 (#3369)
	assert.Contains(t, rec.Body.String(), `"message":"Mutee is yourself."`)
}

func TestCreate_NoSuchUser(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{"userId":"ghost"}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestCreate_AlreadyMuting(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")
	c1, _ := newReq(t, `{"userId":"bob"}`)
	setUser(c1, "alice")
	require.NoError(t, h.Create(c1))

	c2, rec := newReq(t, `{"userId":"bob"}`)
	setUser(c2, "alice")
	require.NoError(t, h.Create(c2))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// failingMutingRepo causes Create to fail.
type failingMutingRepo struct {
	*testutil.MockMutingRepository
}

func (f *failingMutingRepo) Create(_ *model.Muting) error {
	return testutil.ErrNotFound
}

func TestCreate_RepoError(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	addUser(userRepo, "alice")
	addUser(userRepo, "bob")
	idGen, _ := id.NewGenerator("aidx")
	svc := coremuting.NewService(userRepo, &failingMutingRepo{MockMutingRepository: testutil.NewMockMutingRepository()}, idGen)
	h := NewHandler(svc, nil, nil, nil, nil)

	c, rec := newReq(t, `{"userId":"bob"}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestDelete_Success(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")
	c1, _ := newReq(t, `{"userId":"bob"}`)
	setUser(c1, "alice")
	require.NoError(t, h.Create(c1))

	c2, rec := newReq(t, `{"userId":"bob"}`)
	setUser(c2, "alice")
	require.NoError(t, h.Delete(c2))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

func TestDelete_InvalidParam(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{}`)
	setUser(c, "alice")
	require.NoError(t, h.Delete(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestDelete_Self(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{"userId":"alice"}`)
	setUser(c, "alice")
	require.NoError(t, h.Delete(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	// 本家と同じ文言 (#3369)
	assert.Contains(t, rec.Body.String(), `"message":"Mutee is yourself."`)
}

func TestDelete_NotMuting(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")
	c, rec := newReq(t, `{"userId":"bob"}`)
	setUser(c, "alice")
	require.NoError(t, h.Delete(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "NOT_MUTING")
}

// A user that does not exist is NO_SUCH_USER, not NOT_MUTING: upstream looks up
// the user before the relation (#3760).
func TestDelete_NoSuchUser(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	c, rec := newReq(t, `{"userId":"nosuchuser1"}`)
	setUser(c, "alice")
	require.NoError(t, h.Delete(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":"NO_SUCH_USER"`)
	assert.Contains(t, rec.Body.String(), "b851d00b-8ab1-4a56-8b1b-e24187cb48ef")
}

// failingDeleteMutingRepo lets us trigger Delete error.
type failingDeleteMutingRepo struct {
	*testutil.MockMutingRepository
}

func (f *failingDeleteMutingRepo) Delete(_ *model.Muting) error {
	return testutil.ErrNotFound
}

func TestDelete_RepoError(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	addUser(userRepo, "alice")
	addUser(userRepo, "bob")
	mock := testutil.NewMockMutingRepository()
	mock.Mutings["m1"] = &model.Muting{ID: "m1", MuterID: "alice", MuteeID: "bob"}
	idGen, _ := id.NewGenerator("aidx")
	svc := coremuting.NewService(userRepo, &failingDeleteMutingRepo{MockMutingRepository: mock}, idGen)
	h := NewHandler(svc, nil, nil, nil, nil)

	c, rec := newReq(t, `{"userId":"bob"}`)
	setUser(c, "alice")
	require.NoError(t, h.Delete(c))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestList_OK(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")
	c1, _ := newReq(t, `{"userId":"bob","expiresAt":2000000000000}`)
	setUser(c1, "alice")
	require.NoError(t, h.Create(c1))

	c, rec := newReq(t, `{}`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	assert.Equal(t, http.StatusOK, rec.Code)

	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	shapetest.Assert(t, "Muting", resp[0]) // L3 (#1286)
}

// TestList_EmbedsRelationFlags: mute/list の埋め込み mutee に viewer-relation
// flag が付与される (#1912)。mute 一覧なので isMuted=true。
func TestList_EmbedsRelationFlags(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	mutingRepo := testutil.NewMockMutingRepository()
	idGen, _ := id.NewGenerator("aidx")
	svc := coremuting.NewService(userRepo, mutingRepo, idGen)
	h := NewHandler(svc, userRepo, idGen, nil, nil)
	h.SetRelationRepos(userrelation.Repos{
		Following:     testutil.NewMockFollowingRepository(),
		Blocking:      testutil.NewMockBlockingRepository(),
		Muting:        mutingRepo,
		RenoteMuting:  testutil.NewMockRenoteMutingRepository(),
		FollowRequest: testutil.NewMockFollowRequestRepository(),
	})
	addUser(userRepo, "alice")
	addUser(userRepo, "bob")
	c1, _ := newReq(t, `{"userId":"bob"}`)
	setUser(c1, "alice")
	require.NoError(t, h.Create(c1))

	c, rec := newReq(t, `{}`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	mutee, ok := resp[0]["mutee"].(map[string]any)
	require.True(t, ok, "muting row must embed mutee")
	assert.Equal(t, true, mutee["isMuted"], "mute 一覧の mutee は isMuted=true")
	assert.Equal(t, false, mutee["isFollowing"])
	assert.Equal(t, false, mutee["isBlocking"])
}

// modStub implements ModeratorChecker for the count-gate tests.
type modStub struct{ mods map[string]bool }

func (m modStub) IsModerator(id string) bool { return m.mods[id] }

// newGatedHandler wires relation + moderator repos and returns a handler with a
// muted "bob" whose followersVisibility=followers and followersCount=7.
func newGatedHandler(t *testing.T, mod ModeratorChecker) (*Handler, *httptest.ResponseRecorder, *echo.Context) {
	t.Helper()
	userRepo := testutil.NewMockUserRepository()
	mutingRepo := testutil.NewMockMutingRepository()
	idGen, _ := id.NewGenerator("aidx")
	svc := coremuting.NewService(userRepo, mutingRepo, idGen)
	h := NewHandler(svc, userRepo, idGen, nil, nil)
	h.SetRelationRepos(userrelation.Repos{
		Following: testutil.NewMockFollowingRepository(),
		Muting:    mutingRepo,
	})
	if mod != nil {
		h.SetModeratorChecker(mod)
	}
	userRepo.Users["alice"] = &model.User{ID: "alice", Username: "alice"}
	userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob", FollowersCount: 7}
	userRepo.Profiles["bob"] = &model.UserProfile{
		UserID:              "bob",
		FollowersVisibility: model.FollowingVisibilityFollowers,
		FollowingVisibility: model.FollowingVisibilityPublic,
	}
	c1, _ := newReq(t, `{"userId":"bob"}`)
	setUser(c1, "alice")
	require.NoError(t, h.Create(c1))
	c, rec := newReq(t, `{}`)
	setUser(c, "alice")
	return h, rec, c
}

// TestList_GatesFollowersCount: followers-only count を非フォロワー viewer に
// leak させない (#1985)。
func TestList_GatesFollowersCount(t *testing.T) {
	h, rec, c := newGatedHandler(t, nil)
	require.NoError(t, h.List(c))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	mutee := resp[0]["mutee"].(map[string]any)
	assert.EqualValues(t, 0, mutee["followersCount"], "followers-only count は非フォロワーに leak しない (#1985)")
}

// TestList_ModeratorSeesFollowersCount: moderator viewer には gate をかけず
// count をそのまま見せる (upstream iAmModerator、#1985)。
func TestList_ModeratorSeesFollowersCount(t *testing.T) {
	h, rec, c := newGatedHandler(t, modStub{mods: map[string]bool{"alice": true}})
	require.NoError(t, h.List(c))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	mutee := resp[0]["mutee"].(map[string]any)
	assert.EqualValues(t, 7, mutee["followersCount"], "moderator viewer には count を見せる (#1985)")
}

func TestList_LimitOutOfRangeRejected(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{"limit":1000}`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestList_InvalidJSON(t *testing.T) {
	h, _ := newHandler(t)
	c, rec := newReq(t, `{invalid`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// failingListMutingRepo causes List to fail.
type failingListMutingRepo struct {
	*testutil.MockMutingRepository
}

func (f *failingListMutingRepo) ListByMuter(_, _, _ string, _, _ int) ([]*model.Muting, error) {
	return nil, testutil.ErrNotFound
}

func TestList_RepoError(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	idGen, _ := id.NewGenerator("aidx")
	svc := coremuting.NewService(userRepo, &failingListMutingRepo{MockMutingRepository: testutil.NewMockMutingRepository()}, idGen)
	h := NewHandler(svc, nil, nil, nil, nil)

	c, rec := newReq(t, `{}`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// **列に入らないカーソルは 400 (#3025)。** NUL を含む値は `id < ?` の bind
// parameter に載せた時点で PostgreSQL が落とすので (手元の simple protocol で
// SQLSTATE 08P01、本番の pgx extended protocol で 22021)、そのまま repository へ
// 渡すと**認証済みの一般利用者がパラメータ 1 文字で 500 を起こせる**。
//
// **JSON では NUL をエスケープで送る。** 生バイトを body に載せると JSON として
// 不正になり、`Bind` の 400 で guard まで届かない (= 何も検証しないまま緑になる)。
func TestList_RejectsUnstorableCursor(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"untilId に NUL", `{"untilId":"a\u0000b"}`},
		{"sinceId に NUL", `{"sinceId":"a\u0000b"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newHandler(t)
			addUser(repo, "alice")
			c, rec := newReq(t, tt.body)
			setUser(c, "alice")
			require.NoError(t, h.List(c))
			assert.Equal(t, http.StatusBadRequest, rec.Code,
				"列に入らないカーソルを repository へ渡している (SELECT がそこで落ちる)")
			assert.Contains(t, rec.Body.String(), "INVALID_PARAM")
		})
	}
}

// 正常なカーソルは通る (guard を広げすぎると全ページングが 400 になる)。
func TestList_AcceptsOrdinaryCursor(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	c, rec := newReq(t, `{"untilId":"9abcdef0123456"}`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	assert.Equal(t, http.StatusOK, rec.Code)
}

// expiresAt: 0 は無期限のミュートを作ること (upstream は 0 を falsy として null に倒す)。
//
// 0 を 1970 年として扱うと「失効済み」の no-op 分岐に入り、204 なのにミュートが
// 作られなかった。
func TestCreate_ExpiresAtZeroIsPermanent(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	mutingRepo := testutil.NewMockMutingRepository()
	idGen, _ := id.NewGenerator("aidx")
	h := NewHandler(coremuting.NewService(userRepo, mutingRepo, idGen), userRepo, idGen, nil, nil)
	addUser(userRepo, "alice")
	addUser(userRepo, "bob")

	c, rec := newReq(t, `{"userId":"bob","expiresAt":0}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	assert.Equal(t, http.StatusNoContent, rec.Code)
	ok, err := mutingRepo.Exists("alice", "bob")
	require.NoError(t, err)
	require.True(t, ok, "expiresAt: 0 でミュートが作られなかった")
	m, err := mutingRepo.FindByPair("alice", "bob")
	require.NoError(t, err)
	assert.Nil(t, m.ExpiresAt, "無期限のはず")
}

// listAfterTwoCreates makes alice target bob and carol, then lists with body.
func listAfterTwoCreates(t *testing.T, body string) []map[string]any {
	t.Helper()
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")
	addUser(repo, "carol")
	for _, target := range []string{"bob", "carol"} {
		c, rec := newReq(t, `{"userId":"`+target+`"}`)
		setUser(c, "alice")
		require.NoError(t, h.Create(c))
		require.Less(t, rec.Code, 300, rec.Body.String())
	}
	c, rec := newReq(t, body)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

// list accepts an integer-valued fraction for limit / sinceDate / untilDate,
// as upstream's ajv does for an integer (#3760).
func TestList_AcceptsIntegerValuedFractions(t *testing.T) {
	assert.Len(t, listAfterTwoCreates(t, `{"limit":1.0,"untilDate":1e15}`), 1)
	assert.Len(t, listAfterTwoCreates(t, `{"sinceDate":1e1}`), 2)
	assert.Empty(t, listAfterTwoCreates(t, `{"sinceDate":1e15}`), "sinceDate is read, not just accepted")
}

// list does not read offset, which upstream's paramDef does not have:
// upstream ignores it and answers from the top (#3760).
func TestList_IgnoresOffset(t *testing.T) {
	assert.Len(t, listAfterTwoCreates(t, `{"offset":1}`), 2)
	assert.Len(t, listAfterTwoCreates(t, `{"offset":"x"}`), 2)
}

// expiresAt accepts an integer-valued fraction, as upstream's ajv does for an
// integer (#3760).
func TestCreate_ExpiresAtAcceptsIntegerValuedFraction(t *testing.T) {
	h, repo := newHandler(t)
	addUser(repo, "alice")
	addUser(repo, "bob")
	c, rec := newReq(t, `{"userId":"bob","expiresAt":2e12}`)
	setUser(c, "alice")
	require.NoError(t, h.Create(c))
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	c, rec = newReq(t, `{}`)
	setUser(c, "alice")
	require.NoError(t, h.List(c))
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	assert.Equal(t, "2033-05-18T03:33:20.000Z", resp[0]["expiresAt"])
}

// 保存できる範囲を超えた期限は 400 にし、ミュートを作らない。過去の側は本家と同じく
// 何もせずに 204 を返す (#4575)。
func TestCreate_ExpiresAtOutOfRange(t *testing.T) {
	for _, c := range []struct {
		ms    int64
		want  int
		muted bool
	}{
		{jsdate.MaxStorableMillis, http.StatusNoContent, true},
		{jsdate.MaxStorableMillis + 1, http.StatusBadRequest, false},
		{math.MaxInt64, http.StatusBadRequest, false},
		{math.MinInt64, http.StatusNoContent, false},
	} {
		userRepo := testutil.NewMockUserRepository()
		mutingRepo := testutil.NewMockMutingRepository()
		idGen, err := id.NewGenerator("aidx")
		require.NoError(t, err)
		h := NewHandler(coremuting.NewService(userRepo, mutingRepo, idGen), userRepo, idGen, nil, nil)
		addUser(userRepo, "alice")
		addUser(userRepo, "bob")

		req, rec := newReq(t, fmt.Sprintf(`{"userId":"bob","expiresAt":%d}`, c.ms))
		setUser(req, "alice")
		require.NoError(t, h.Create(req))
		assert.Equal(t, c.want, rec.Code, "%d", c.ms)
		if c.want == http.StatusBadRequest {
			assert.Contains(t, rec.Body.String(), `"code":"INVALID_PARAM"`)
		}
		muted, err := mutingRepo.Exists("alice", "bob")
		require.NoError(t, err)
		assert.Equal(t, c.muted, muted, "%d", c.ms)
	}
}
