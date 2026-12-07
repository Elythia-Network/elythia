package repository

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAccessTokenRepository_FindByHash(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	user := insertTestUser(t, "u_atf_1", "tokenuser")
	defer cleanupUser(t, user.ID)

	token := &model.AccessToken{
		ID:     "at_atf_1",
		Token:  "rawtoken123",
		Hash:   "testhash123",
		UserID: user.ID,
	}
	require.NoError(t, testDB.Create(token).Error)
	defer testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, token.ID)

	found, err := repo.FindByHash("testhash123")
	require.NoError(t, err)
	assert.Equal(t, token.ID, found.ID)
	assert.NotNil(t, found.User)
	assert.Equal(t, user.ID, found.User.ID)
}

func TestAccessTokenRepository_FindByHash_NotFound(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)

	_, err := repo.FindByHash("nonexistent_hash")
	assert.Error(t, err)
}

func TestAccessTokenRepository_FindByHashOrToken(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	user := insertTestUser(t, "u_atfh_1", "tokenuser_or")
	defer cleanupUser(t, user.ID)

	// 2 種類の token を作って両 path を verify する:
	//   miauthToken = miauth/gen-token と同じ shape (hash 列で hit する)
	//   appToken    = auth/accept と同じ shape (hash = sha256(token+secret) なので
	//                 hash 列では miss、raw token 列で hit する)
	miauthToken := &model.AccessToken{
		ID:     "at_atfh_miauth",
		Token:  "raw_miauth_xyz",
		Hash:   "hash_miauth_xyz",
		UserID: user.ID,
	}
	require.NoError(t, testDB.Create(miauthToken).Error)
	defer testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, miauthToken.ID)

	appToken := &model.AccessToken{
		ID:     "at_atfh_app",
		Token:  "raw_app_xyz",
		Hash:   "hash_app_with_secret",
		UserID: user.ID,
	}
	require.NoError(t, testDB.Create(appToken).Error)
	defer testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, appToken.ID)

	t.Run("hits via hash column (miauth path)", func(t *testing.T) {
		found, err := repo.FindByHashOrToken("hash_miauth_xyz", "raw_miauth_xyz")
		require.NoError(t, err)
		assert.Equal(t, miauthToken.ID, found.ID)
		assert.NotNil(t, found.User)
	})

	t.Run("hits via token column (app/auth path)", func(t *testing.T) {
		// hash 値は middleware が知らない (= sha256(token+secret))。
		// raw token 列で OR 検索が hit するはず。
		found, err := repo.FindByHashOrToken("sha256_of_raw_app_xyz_alone", "raw_app_xyz")
		require.NoError(t, err)
		assert.Equal(t, appToken.ID, found.ID)
		assert.NotNil(t, found.User)
	})

	t.Run("not found when neither matches", func(t *testing.T) {
		_, err := repo.FindByHashOrToken("nonexistent_hash", "nonexistent_token")
		assert.Error(t, err)
	})

	// 本家の app 認証のクライアントは i = sha256(accessToken + appSecret) を送る。
	// 提示された値 (小文字にして) が hash 列と一致すれば引ける (#3490)。
	t.Run("hits when the presented value is the stored hash (upstream app form)", func(t *testing.T) {
		found, err := repo.FindByHashOrToken("sha256_of_presented_value", "HASH_APP_WITH_SECRET")
		require.NoError(t, err)
		assert.Equal(t, appToken.ID, found.ID)
	})
}

// 1 文で複数のトークンの lastUsedAt を書き、より新しい値は戻さない (#3065)。
func TestAccessTokenRepository_TouchLastUsedAt(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	user := insertTestUser(t, "u_attouch_1", "tokentouch")
	defer cleanupUser(t, user.ID)
	base := time.Date(2026, 12, 8, 1, 2, 3, 456000000, time.UTC)
	later := base.Add(time.Hour)
	mk := func(id string, lastUsed *time.Time) {
		t.Helper()
		require.NoError(t, testDB.Create(&model.AccessToken{ID: id, Token: "raw_" + id, Hash: "hash_" + id, UserID: user.ID, LastUsedAt: lastUsed}).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, id) })
	}
	mk("at_touch_null", nil)
	mk("at_touch_old", &base)
	mk("at_touch_newer", &later)
	mk("at_touch_other", &base)

	require.NoError(t, repo.TouchLastUsedAt(nil))
	require.NoError(t, repo.TouchLastUsedAt(map[string]time.Time{
		"at_touch_null":    base.Add(time.Minute),
		"at_touch_old":     base.Add(2 * time.Minute),
		"at_touch_newer":   base.Add(3 * time.Minute),
		"at_touch_missing": base,
	}))
	got := func(id string) *time.Time {
		t.Helper()
		tok, err := repo.FindByID(id)
		require.NoError(t, err)
		return tok.LastUsedAt
	}
	for id, want := range map[string]time.Time{
		"at_touch_null":  base.Add(time.Minute),
		"at_touch_old":   base.Add(2 * time.Minute),
		"at_touch_newer": later,
		"at_touch_other": base,
	} {
		v := got(id)
		require.NotNil(t, v, id)
		assert.True(t, want.Equal(*v), "%s: want %v, got %v", id, want, *v)
	}
}

// 別のトランザクションが鍵を持つ行は、待たずに飛ばし、ほかの行は書く (#3065)。
// 待つと、行を消しているトランザクションと deadlock になりうる。
func TestAccessTokenRepository_TouchLastUsedAtSkipsLockedRows(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	user := insertTestUser(t, "u_attouch_2", "tokentouch2")
	defer cleanupUser(t, user.ID)
	for _, id := range []string{"at_touch_locked", "at_touch_free"} {
		require.NoError(t, testDB.Create(&model.AccessToken{ID: id, Token: "raw_" + id, Hash: "hash_" + id, UserID: user.ID}).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, id) })
	}
	tx := testDB.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	require.NoError(t, tx.Exec(`SELECT 1 FROM "access_token" WHERE id = ? FOR UPDATE`, "at_touch_locked").Error)

	at := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	done := make(chan error, 1)
	go func() {
		done <- repo.TouchLastUsedAt(map[string]time.Time{"at_touch_locked": at, "at_touch_free": at})
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		tx.Rollback()
		<-done
		t.Fatal("TouchLastUsedAt waited for a locked row")
	}
	free, err := repo.FindByID("at_touch_free")
	require.NoError(t, err)
	require.NotNil(t, free.LastUsedAt)
	assert.True(t, at.Equal(*free.LastUsedAt))
	require.NoError(t, tx.Rollback().Error)
	locked, err := repo.FindByID("at_touch_locked")
	require.NoError(t, err)
	assert.Nil(t, locked.LastUsedAt)
}

// アプリごとに数え、appId の無いトークンは名前ごとにまとめる (#3065)。
func TestAccessTokenRepository_SummarizeByApp(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	u1 := insertTestUser(t, "u_atsum_1", "tokensum1")
	defer cleanupUser(t, u1.ID)
	u2 := insertTestUser(t, "u_atsum_2", "tokensum2")
	defer cleanupUser(t, u2.ID)
	require.NoError(t, testDB.Create(&model.App{ID: "app_atsum", Secret: "secret_atsum", Name: "SumApp", Permission: model.StringArray{}}).Error)
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "app" WHERE id = ?`, "app_atsum") })
	older := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	appID := "app_atsum"
	miauth := "SumMiAuthTool"
	mk := func(id string, user *model.User, app, name *string, lastUsed *time.Time) {
		t.Helper()
		require.NoError(t, testDB.Create(&model.AccessToken{ID: id, Token: "raw_" + id, Hash: "hash_" + id, UserID: user.ID, AppID: app, Name: name, LastUsedAt: lastUsed}).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, id) })
	}
	before, beforeGroups, beforeTokens, err := repo.SummarizeByApp(10000)
	require.NoError(t, err)
	mk("at_sum_a1", u1, &appID, nil, &older)
	mk("at_sum_a2", u1, &appID, nil, &newer)
	mk("at_sum_a3", u2, &appID, nil, nil)
	mk("at_sum_m1", u1, nil, &miauth, nil)
	mk("at_sum_m2", u2, nil, &miauth, &older)

	groups, totalGroups, totalTokens, err := repo.SummarizeByApp(10000)
	require.NoError(t, err)
	assert.Equal(t, beforeGroups+2, totalGroups)
	assert.Equal(t, beforeTokens+5, totalTokens)
	assert.Len(t, groups, len(before)+2)
	var app, mi *AccessTokenAppGroup
	for i := range groups {
		g := &groups[i]
		if g.AppID != nil && *g.AppID == appID {
			app = g
		}
		if g.AppID == nil && g.Name != nil && *g.Name == miauth {
			mi = g
		}
	}
	require.NotNil(t, app)
	require.NotNil(t, mi)
	assert.Equal(t, "SumApp", *app.Name, "the app's name, not the token's")
	assert.EqualValues(t, 3, app.Tokens)
	assert.EqualValues(t, 2, app.Users)
	require.NotNil(t, app.LastUsedAt)
	assert.True(t, newer.Equal(*app.LastUsedAt))
	assert.EqualValues(t, 2, mi.Tokens)
	assert.EqualValues(t, 2, mi.Users)
	require.NotNil(t, mi.LastUsedAt)
	assert.True(t, older.Equal(*mi.LastUsedAt))

	// 多い順に limit まで。
	top, topGroups, topTokens, err := repo.SummarizeByApp(1)
	require.NoError(t, err)
	require.Len(t, top, 1)
	assert.Equal(t, totalGroups, topGroups, "the totals count every group, not only the returned ones")
	assert.Equal(t, totalTokens, topTokens)
}

// 数の多い順に並べ、同じ数なら名前の順 (名前の無いものは後ろ)、次に appId の順にする (#3065)。
func TestAccessTokenRepository_SummarizeByAppOrder(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	user := insertTestUser(t, "u_atord_1", "tokenord")
	defer cleanupUser(t, user.ID)
	n := 0
	mk := func(app, name *string) {
		t.Helper()
		n++
		id := fmt.Sprintf("at_ord_%02d", n)
		require.NoError(t, testDB.Create(&model.AccessToken{ID: id, Token: "raw_" + id, Hash: "hash_" + id, UserID: user.ID, AppID: app, Name: name}).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, id) })
	}
	s := func(v string) *string { return &v }
	// 期待する順と逆に作る (並びの条件が欠けたときに、作った順で偶然そろわないように)。
	// app の行が無い appId は、名前が null のまとまりになる。
	for _, c := range "fedcba" {
		mk(s("zzord_app_"+string(c)), nil)
	}
	for _, c := range "edcba" {
		mk(nil, s("zzord-name-"+string(c)))
	}
	// 3 個のまとまり (先頭に来る)。
	mk(nil, s("zzord-name-c"))
	mk(nil, s("zzord-name-c"))

	groups, _, _, err := repo.SummarizeByApp(10000)
	require.NoError(t, err)
	var got []string
	for _, g := range groups {
		switch {
		case g.AppID != nil && strings.HasPrefix(*g.AppID, "zzord_"):
			got = append(got, "app:"+*g.AppID)
		case g.AppID == nil && g.Name != nil && strings.HasPrefix(*g.Name, "zzord-"):
			got = append(got, fmt.Sprintf("name:%s:%d", *g.Name, g.Tokens))
		}
	}
	assert.Equal(t, []string{
		"name:zzord-name-c:3",
		"name:zzord-name-a:1",
		"name:zzord-name-b:1",
		"name:zzord-name-d:1",
		"name:zzord-name-e:1",
		"app:zzord_app_a",
		"app:zzord_app_b",
		"app:zzord_app_c",
		"app:zzord_app_d",
		"app:zzord_app_e",
		"app:zzord_app_f",
	}, got)
}

// 管理の権限を持つトークンだけを、新しい順に返す (#3065)。
func TestAccessTokenRepository_ListAdminScoped(t *testing.T) {
	repo := NewAccessTokenRepository(testDB)
	user := insertTestUser(t, "u_atadm_1", "tokenadm")
	defer cleanupUser(t, user.ID)
	mk := func(id string, perm ...string) {
		t.Helper()
		require.NoError(t, testDB.Create(&model.AccessToken{ID: id, Token: "raw_" + id, Hash: "hash_" + id, UserID: user.ID, Permission: model.StringArray(perm)}).Error)
		t.Cleanup(func() { testDB.Exec(`DELETE FROM "access_token" WHERE id = ?`, id) })
	}
	mk("zzat_adm_1", "read:account", "read:admin:meta")
	mk("zzat_adm_2", "write:admin:roles")
	mk("zzat_adm_3", "read:account", "write:notes")
	mk("zzat_adm_4")
	// admin を名前の途中に含むだけのものは当たらない。
	mk("zzat_adm_5", "read:administrator")

	ours := func(tokens []*model.AccessToken) []string {
		var ids []string
		for _, tok := range tokens {
			if len(tok.ID) > 8 && tok.ID[:8] == "zzat_adm" {
				ids = append(ids, tok.ID)
			}
		}
		return ids
	}
	got, err := repo.ListAdminScoped(100, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"zzat_adm_2", "zzat_adm_1"}, ours(got))
	got, err = repo.ListAdminScoped(100, "zzat_adm_2")
	require.NoError(t, err)
	assert.Equal(t, []string{"zzat_adm_1"}, ours(got))
	got, err = repo.ListAdminScoped(1, "")
	require.NoError(t, err)
	require.Len(t, got, 1)
}
