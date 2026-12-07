package admin_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

type stubAccessTokenReader struct {
	groups      []repository.AccessTokenAppGroup
	totalGroups int64
	totalTokens int64
	tokens      []*model.AccessToken
	err         error
	gotLimit    int
	gotUntil    string
}

func (s *stubAccessTokenReader) SummarizeByApp(limit int) ([]repository.AccessTokenAppGroup, int64, int64, error) {
	s.gotLimit = limit
	return s.groups, s.totalGroups, s.totalTokens, s.err
}

func (s *stubAccessTokenReader) ListAdminScoped(limit int, untilID string) ([]*model.AccessToken, error) {
	s.gotLimit, s.gotUntil = limit, untilID
	return s.tokens, s.err
}

// アプリごとの数を、全体の数と一緒に返す (#3065)。
func TestAccessTokenApps(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := &stubAccessTokenReader{totalGroups: 5, totalTokens: 9, groups: []repository.AccessTokenAppGroup{
		{AppID: strp("app1"), Name: strp("Client"), Tokens: 4, Users: 3, LastUsedAt: &at},
		{Name: strp("MiAuth tool"), Tokens: 2, Users: 1},
	}}
	h.SetAccessTokenReader(r)

	rec := doPost(h.AccessTokenApps, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"totalGroups":5,"totalTokens":9,"groups":[
		{"appId":"app1","name":"Client","tokens":4,"users":3,"lastUsedAt":"2026-12-01T00:00:00.000Z"},
		{"appId":null,"name":"MiAuth tool","tokens":2,"users":1,"lastUsedAt":null}
	]}`, rec.Body.String())
	assert.Equal(t, 200, r.gotLimit)

	r.groups = nil
	rec = doPost(h.AccessTokenApps, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"totalGroups":5,"totalTokens":9,"groups":[]}`, rec.Body.String(), "groups is an array, not null")

	r.err = errors.New("db down")
	assert.Equal(t, http.StatusInternalServerError, doPost(h.AccessTokenApps, `{}`, adminUser).Code)
	assert.Equal(t, http.StatusBadRequest, doPost(h.AccessTokenApps, `[]`, adminUser).Code)
}

// 管理の権限を持つトークンを、値と hash を出さずに返す (#3065)。
func TestAccessTokensAdminScoped(t *testing.T) {
	h, userRepo, _, _ := newTestHandler(t)
	userRepo.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
	used := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)
	r := &stubAccessTokenReader{tokens: []*model.AccessToken{
		{ID: "aaaaaaaaaa0001", Token: "secret-token", Hash: "secret-hash", UserID: "u1", Name: strp("Bot"),
			Permission: model.StringArray{"write:admin:meta", "read:account", "read:admin:abuse-user-reports", "write:admin:roles"}, LastUsedAt: &used},
		{ID: "aaaaaaaaaa0002", Token: "secret-token-2", Hash: "secret-hash-2", UserID: "gone", AppID: strp("app1"),
			App: &model.App{ID: "app1", Name: "Client"}, Permission: model.StringArray{"read:admin:meta"}},
	}}
	h.SetAccessTokenReader(r)

	rec := doPost(h.AccessTokensAdminScoped, `{"limit":5,"untilId":"aaaaaaaaaa0009"}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.String()
	assert.NotContains(t, body, "secret")
	assert.Equal(t, 5, r.gotLimit)
	assert.Equal(t, "aaaaaaaaaa0009", r.gotUntil)
	var got []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got, 2)
	assert.Equal(t, "Bot", got[0]["name"])
	assert.Equal(t, "alice", got[0]["user"].(map[string]any)["username"])
	assert.Equal(t, []any{"write:admin:meta", "read:account", "read:admin:abuse-user-reports", "write:admin:roles"}, got[0]["permission"])
	assert.Equal(t, []any{"read:admin:abuse-user-reports", "write:admin:meta", "write:admin:roles"}, got[0]["adminPermission"], "admin permissions only, sorted")
	assert.Equal(t, "2026-12-02T03:04:05.000Z", got[0]["lastUsedAt"])
	assert.NotNil(t, got[0]["createdAt"])
	assert.Nil(t, got[0]["appId"])
	// 名前の無いトークンはアプリの名前を出す。引けない利用者は null で、id は残す。
	assert.Equal(t, "Client", got[1]["name"])
	assert.Equal(t, "app1", got[1]["appId"])
	assert.Nil(t, got[1]["user"])
	assert.Equal(t, "gone", got[1]["userId"])
	assert.Nil(t, got[1]["lastUsedAt"])

	// 既定の件数。
	rec = doPost(h.AccessTokensAdminScoped, `{}`, adminUser)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 30, r.gotLimit)
	assert.Empty(t, r.gotUntil)

	for _, body := range []string{`{"limit":0}`, `{"limit":101}`, `{"untilId":"a\u0000b"}`, `[]`} {
		assert.Equal(t, http.StatusBadRequest, doPost(h.AccessTokensAdminScoped, body, adminUser).Code, body)
	}
	r.err = errors.New("db down")
	assert.Equal(t, http.StatusInternalServerError, doPost(h.AccessTokensAdminScoped, `{}`, adminUser).Code)
}

// 読み出し元が無ければ 500 にし、空の結果を返さない (#2792)。
func TestAccessTokens_NotWired(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	assert.Equal(t, http.StatusInternalServerError, doPost(h.AccessTokenApps, `{}`, adminUser).Code)
	assert.Equal(t, http.StatusInternalServerError, doPost(h.AccessTokensAdminScoped, `{}`, adminUser).Code)
}

// 利用者を引けなければ 500。
func TestAccessTokensAdminScoped_UserLookupFails(t *testing.T) {
	h, userRepo, _, _ := newTestHandler(t)
	userRepo.FindManyByIDsErr = errors.New("db down")
	h.SetAccessTokenReader(&stubAccessTokenReader{tokens: []*model.AccessToken{{ID: "aaaaaaaaaa0001", UserID: "u1", Permission: model.StringArray{"read:admin:meta"}}}})
	assert.Equal(t, http.StatusInternalServerError, doPost(h.AccessTokensAdminScoped, `{}`, adminUser).Code)
}
