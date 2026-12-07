package repository

import (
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
