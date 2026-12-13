package admin_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

type stubFederationErrorReader struct {
	rows     []model.FederationError
	err      error
	got      []repository.FederationErrorFilter
	keyIDs   map[string][]string
	keysErr  error
	summary  repository.FederationErrorSummary
	sumErr   error
	sumSince []time.Time
}

func (s *stubFederationErrorReader) Summarize(f repository.FederationErrorFilter, since time.Time) (repository.FederationErrorSummary, error) {
	s.got = append(s.got, f)
	s.sumSince = append(s.sumSince, since)
	return s.summary, s.sumErr
}

func (s *stubFederationErrorReader) KeyIDsOfUser(userID string) ([]string, error) {
	return s.keyIDs[userID], s.keysErr
}

func (s *stubFederationErrorReader) List(f repository.FederationErrorFilter) ([]model.FederationError, error) {
	s.got = append(s.got, f)
	return s.rows, s.err
}

func (s *stubFederationErrorReader) last() repository.FederationErrorFilter {
	return s.got[len(s.got)-1]
}

// 記録を新しい順に返し、絞り込みはそのまま repository へ渡す (#4419)。
func TestFederationErrors(t *testing.T) {
	h, userRepo, _, _ := newTestHandler(t)
	at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	actor := "https://remote.example/users/alice"
	status := 401
	r := &stubFederationErrorReader{rows: []model.FederationError{
		{ID: "e2", CreatedAt: at, LastSeenAt: at.Add(30 * time.Second), Count: 4, Direction: "outbound", Host: "remote.example",
			LocalUserID: new("u1"), ActivityType: new("Create"), ActivityID: new("https://local.example/notes/1/activity"),
			Reason: "unauthorized", HTTPStatus: &status, Message: "401 Unauthorized"},
		{ID: "e1", CreatedAt: at, LastSeenAt: at, Count: 1, Direction: "inbound", Host: "remote.example",
			ActorURI: &actor, Reason: "signature_invalid", Verified: true},
	}}
	h.SetFederationErrorReader(r)

	rec := doPost(h.FederationErrors, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"retentionDays":7,"items":[
		{"id":"e2","createdAt":"2026-12-10T00:00:00.000Z","lastSeenAt":"2026-12-10T00:00:30.000Z","count":4,
		 "direction":"outbound","host":"remote.example","actorUri":null,"localUserId":"u1","activityType":"Create",
		 "activityId":"https://local.example/notes/1/activity","reason":"unauthorized","httpStatus":401,"message":"401 Unauthorized","verified":false},
		{"id":"e1","createdAt":"2026-12-10T00:00:00.000Z","lastSeenAt":"2026-12-10T00:00:00.000Z","count":1,
		 "direction":"inbound","host":"remote.example","actorUri":"https://remote.example/users/alice","localUserId":null,
		 "activityType":null,"activityId":null,"reason":"signature_invalid","httpStatus":null,"message":"","verified":true}
	]}`, rec.Body.String())
	assert.Equal(t, repository.FederationErrorFilter{Limit: 30}, r.last(), "既定は絞らず30件")

	rec = doPost(h.FederationErrors, `{"host":"Remote.Example","userId":"u1","direction":"outbound","reason":"unauthorized","untilId":"e9","sinceId":"e0","limit":5}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, repository.FederationErrorFilter{Host: "remote.example", LocalUserID: "u1", Direction: "outbound",
		Reason: "unauthorized", SinceID: "e0", UntilID: "e9", Limit: 5}, r.last(), "host は正規化して渡す")

	// actor は URI ならそのまま、@user@host なら知っている利用者の URI で絞る。
	rec = doPost(h.FederationErrors, `{"actor":"`+actor+`"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{actor}, r.last().ActorURIs, "知らない URI はそのまま")
	rec = doPost(h.FederationErrors, `{"actor":"`+actor+`#main-key"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{actor}, r.last().ActorURIs, "keyId の fragment は外す")

	host := "remote.example"
	bobURI := "https://remote.example/users/bob"
	require.NoError(t, userRepo.Create(&model.User{ID: "rbob", Username: "Bob", UsernameLower: "bob", Host: &host, URI: &bobURI}))
	// 知っている利用者は、URI に加えて、鍵の keyId から fragment を外した URL でも引く
	// (fragment の無い keyId で残った行のため)。重なりは 1 つにする。
	r.keyIDs = map[string][]string{"rbob": {bobURI + "#main-key", bobURI + "/ed25519-key"}}
	want := []string{bobURI, bobURI + "/ed25519-key"}
	rec = doPost(h.FederationErrors, `{"actor":"@Bob@Remote.Example"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, want, r.last().ActorURIs)
	rec = doPost(h.FederationErrors, `{"actor":"bob@remote.example"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, want, r.last().ActorURIs)
	rec = doPost(h.FederationErrors, `{"actor":"`+bobURI+`"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, want, r.last().ActorURIs, "知っている利用者の URI でも鍵から引く")

	r.rows = nil
	rec = doPost(h.FederationErrors, `{"host":"none.example"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"retentionDays":7,"items":[]}`, rec.Body.String(), "無ければ空の配列 (null にしない)")
}

// 引数の誤りは 400、未配線と読めないときは 500 (空を返して「失敗は無い」と見せない)。
func TestFederationErrors_Errors(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	rec := doPost(h.FederationErrors, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "未配線")

	r := &stubFederationErrorReader{}
	h.SetFederationErrorReader(r)
	for name, body := range map[string]string{
		"limit 0":       `{"limit":0}`,
		"limit 101":     `{"limit":101}`,
		"limit type":    `{"limit":"5"}`,
		"direction":     `{"direction":"sideways"}`,
		"reason":        `{"reason":"no_such_reason"}`,
		"cursor NUL":    `{"untilId":"a\u0000"}`,
		"host type":     `{"host":1}`,
		"unbindable":    `[`,
		"actor no host": `{"actor":"@alice"}`,
	} {
		rec := doPost(h.FederationErrors, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name)
	}
	for body, code := range map[string]string{
		`{"host":"   x y"}`:                       "INVALID_HOST",
		`{"actor":"@alice"}`:                      "INVALID_ACTOR",
		`{"actor":"ftp://remote.example/u/a"}`:    "INVALID_ACTOR",
		`{"actor":"@alice@ "}`:                    "INVALID_ACTOR",
		`{"actor":"@nobody@remote.example"}`:      "NO_SUCH_ACTOR",
		`{"actor":"https://"}`:                    "INVALID_ACTOR",
		`{"actor":"https://remote.example/u/a%"}`: "INVALID_ACTOR",
	} {
		rec := doPost(h.FederationErrors, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Contains(t, rec.Body.String(), `"code":"`+code+`"`, body)
	}
	assert.Empty(t, r.got, "誤った引数では引かない")

	r.err = errors.New("db down")
	rec = doPost(h.FederationErrors, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "読めないときは 500")
}

// 知っている利用者を引くのに失敗したら 500 (「その相手は知らない」と取り違えない)。
// ローカルの利用者 (URI が無い) は NO_SUCH_ACTOR。
func TestFederationErrors_ActorLookup(t *testing.T) {
	h, userRepo, _, _ := newTestHandler(t)
	h.SetFederationErrorReader(&stubFederationErrorReader{})
	host := "remote.example"
	require.NoError(t, userRepo.Create(&model.User{ID: "rnouri", Username: "nouri", UsernameLower: "nouri", Host: &host}))
	rec := doPost(h.FederationErrors, `{"actor":"@nouri@remote.example"}`, adminUser)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":"NO_SUCH_ACTOR"`)

	userRepo.FindByUsernameLowerFn = func(string, *string) (*model.User, error) { return nil, errors.New("db down") }
	rec = doPost(h.FederationErrors, `{"actor":"@bob@remote.example"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)

	userRepo.FindByURIErr = errors.New("db down")
	rec = doPost(h.FederationErrors, `{"actor":"https://remote.example/users/x"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "URI の引き直しの障害も 500")
	userRepo.FindByURIErr = nil

	uri := "https://remote.example/users/k"
	require.NoError(t, userRepo.Create(&model.User{ID: "rk", Username: "k", UsernameLower: "k", Host: &host, URI: &uri}))
	h.SetFederationErrorReader(&stubFederationErrorReader{keysErr: errors.New("db down")})
	rec = doPost(h.FederationErrors, `{"actor":"`+uri+`"}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "鍵を引けないときも 500")
}

// actor の URI は、まず渡された値のまま引き、見つからなければ # の前で文字列として
// 切って引き直す (URL として組み直さない)。ASCII でない URI も保存値のまま引ける (#4419)。
func TestFederationErrors_ActorURIWithFragmentOrNonASCII(t *testing.T) {
	h, userRepo, _, _ := newTestHandler(t)
	r := &stubFederationErrorReader{}
	h.SetFederationErrorReader(r)
	host := "remote.example"
	jp := "https://remote.example/users/ユーザー"
	hashURI := "https://remote.example/users/a#b"
	require.NoError(t, userRepo.Create(&model.User{ID: "rjp", Username: "jp", UsernameLower: "jp", Host: &host, URI: &jp}))
	require.NoError(t, userRepo.Create(&model.User{ID: "rhash", Username: "hash", UsernameLower: "hash", Host: &host, URI: &hashURI}))

	rec := doPost(h.FederationErrors, `{"actor":"`+jp+`#main-key"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{jp}, r.last().ActorURIs, "# の前で切った保存値のまま引く")

	rec = doPost(h.FederationErrors, `{"actor":"`+hashURI+`"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{hashURI}, r.last().ActorURIs, "# を含む URI の利用者は、切らずに見つかる")

	unknown := "https://remote.example/users/知らない"
	rec = doPost(h.FederationErrors, `{"actor":"`+unknown+`#k"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	got := r.last().ActorURIs
	require.NotEmpty(t, got)
	assert.Equal(t, unknown, got[0], "知らない URI は # の前で切った値で引く")
}

// 件数は一覧と同じ絞り込みで、保持期間 (7 日) の分を数える (#4421)。
func TestFederationErrorsSummary(t *testing.T) {
	h, userRepo, _, _ := newTestHandler(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h.SetClockForTest(func() time.Time { return now })
	r := &stubFederationErrorReader{summary: repository.FederationErrorSummary{Rows: 3, Failures: 17}}
	h.SetFederationErrorReader(r)

	rec := doPost(h.FederationErrorsSummary, `{"host":"Remote.Example","userId":"u1","direction":"outbound","reason":"unauthorized"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"retentionDays":7,"rows":3,"failures":17}`, rec.Body.String())
	assert.Equal(t, repository.FederationErrorFilter{Host: "remote.example", LocalUserID: "u1", Direction: "outbound", Reason: "unauthorized"}, r.last())
	assert.Equal(t, now.Add(-7*24*time.Hour), r.sumSince[len(r.sumSince)-1], "数えるのは保持期間の分だけ")

	host := "remote.example"
	carolURI := "https://remote.example/users/carol"
	require.NoError(t, userRepo.Create(&model.User{ID: "rcarol", Username: "carol", UsernameLower: "carol", Host: &host, URI: &carolURI}))
	r.keyIDs = map[string][]string{"rcarol": {carolURI + "/main-key"}}
	rec = doPost(h.FederationErrorsSummary, `{"actor":"@carol@remote.example"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{carolURI, carolURI + "/main-key"}, r.last().ActorURIs, "相手の解決は一覧と同じ")

	r.summary = repository.FederationErrorSummary{}
	rec = doPost(h.FederationErrorsSummary, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"retentionDays":7,"rows":0,"failures":0}`, rec.Body.String())
}

// 件数の引数の誤りは一覧と同じエラー、未配線と読めないときは 500 (0 件と見せない)。
func TestFederationErrorsSummary_Errors(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	rec := doPost(h.FederationErrorsSummary, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "未配線")

	r := &stubFederationErrorReader{}
	h.SetFederationErrorReader(r)
	for name, body := range map[string]string{
		"direction":  `{"direction":"sideways"}`,
		"reason":     `{"reason":"no_such_reason"}`,
		"host type":  `{"host":1}`,
		"unbindable": `[`,
	} {
		rec := doPost(h.FederationErrorsSummary, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name)
	}
	for body, code := range map[string]string{
		`{"host":"   x y"}`:                  "INVALID_HOST",
		`{"actor":"@alice"}`:                 "INVALID_ACTOR",
		`{"actor":"@nobody@remote.example"}`: "NO_SUCH_ACTOR",
	} {
		rec := doPost(h.FederationErrorsSummary, body, adminUser)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		assert.Contains(t, rec.Body.String(), `"code":"`+code+`"`, body)
	}
	assert.Empty(t, r.got, "誤った引数では数えない")

	r.sumErr = errors.New("db down")
	rec = doPost(h.FederationErrorsSummary, `{}`, adminUser)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "数えられないときは 500")
}
