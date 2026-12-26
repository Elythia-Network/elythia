package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// TestCacheFills_ReadThePrimary pins that the reads whose result a cache keeps
// go to the primary even when dbresolver routes SELECTs to a replica: right
// after an invalidation, a lagging replica still has the old row (#4276).
//
// レプリカの遅延は、同じ DB の中の空の schema で模す (note_primary_test.go と同じ形)。
func TestCacheFills_ReadThePrimary(t *testing.T) {
	replicaSchema := "repo_cachefill_replica"
	require.NoError(t, testDB.Exec("CREATE SCHEMA IF NOT EXISTS "+replicaSchema).Error)
	t.Cleanup(func() { testDB.Exec("DROP SCHEMA IF EXISTS " + replicaSchema + " CASCADE") })
	var primarySchema string
	require.NoError(t, testDB.Raw("SELECT current_schema()").Scan(&primarySchema).Error)
	for _, table := range []string{"user", "user_profile", "role", "role_assignment", "access_token", "instance", "antenna", "emoji", "user_publickey", "user_publickey_extra"} {
		require.NoError(t, testDB.Exec(fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s."%s" (LIKE "%s"."%s" INCLUDING ALL)`,
			replicaSchema, table, primarySchema, table)).Error)
	}
	gdb := openWithReplicaSchema(t, primarySchema, replicaSchema)

	user := insertTestUser(t, "u_cfp", "cfp")
	t.Cleanup(func() { cleanupUser(t, user.ID) })
	uri, host, now := "https://cfp.example/u", "cfp.example", time.Now()
	require.NoError(t, testDB.Model(&model.User{}).Where("id = ?", user.ID).Update("uri", uri).Error)
	create := func(table, id string, row any) {
		t.Helper()
		require.NoError(t, testDB.Create(row).Error)
		t.Cleanup(func() { testDB.Exec(fmt.Sprintf(`DELETE FROM "%s" WHERE id = ?`, table), id) })
	}
	require.NoError(t, NewUserRepository(testDB).CreateProfile(&model.UserProfile{UserID: user.ID}))
	create("role", "r_cfp", &model.Role{ID: "r_cfp", Name: "r", Target: model.RoleTargetManual, UpdatedAt: now, LastUsedAt: now,
		CondFormula: datatypes.JSON("{}"), Policies: datatypes.JSON("{}")})
	create("role_assignment", "ra_cfp", &model.RoleAssignment{ID: "ra_cfp", UserID: user.ID, RoleID: "r_cfp"})
	create("access_token", "at_cfp", &model.AccessToken{ID: "at_cfp", Token: "tok-cfp", Hash: "hash-cfp", UserID: user.ID})
	create("instance", "i_cfp", &model.Instance{ID: "i_cfp", Host: host, FirstRetrievedAt: now})
	create("antenna", "a_cfp", &model.Antenna{ID: "a_cfp", UserID: user.ID, Name: "a", Src: model.AntennaSourceAll, IsActive: true, LastUsedAt: now,
		Keywords: datatypes.JSON("[]"), ExcludeKeywords: datatypes.JSON("[]")})
	require.NoError(t, NewUserPublickeyRepository(testDB).Upsert(&model.UserPublickey{UserID: user.ID, KeyID: uri + "#main-key", KeyPEM: "PEM"}))
	t.Cleanup(func() { _ = NewUserPublickeyRepository(testDB).Delete(user.ID) })
	require.NoError(t, NewUserPublickeyExtraRepository(testDB).Upsert(&model.UserPublickeyExtra{UserID: user.ID, KeyID: uri + "#ed", KeyPEM: "ED", Alg: "ed25519"}))
	t.Cleanup(func() { _ = NewUserPublickeyExtraRepository(testDB).DeleteByUserID(user.ID) })
	create("emoji", "e_cfp", &model.Emoji{ID: "e_cfp", Name: "cfp", OriginalURL: "https://cfp.example/e.png"})

	// テストの前提: 素の SELECT はレプリカへ振られて空振りする。
	var onReplica []string
	require.NoError(t, gdb.Model(&model.User{}).Where("id = ?", user.ID).Pluck("id", &onReplica).Error)
	require.Empty(t, onReplica)

	users, roles, emojis := NewUserRepository(gdb), NewRoleRepository(gdb), NewEmojiRepository(gdb)
	for name, read := range map[string]func() (bool, error){
		"user by id":    func() (bool, error) { u, err := users.FindByID(user.ID); return u != nil, err },
		"user by uri":   func() (bool, error) { u, err := users.FindByURI(uri); return u != nil, err },
		"user by token": func() (bool, error) { u, err := users.FindByToken(*user.Token); return u != nil, err },
		"profile":       func() (bool, error) { p, err := users.FindProfileByUserID(user.ID); return p != nil, err },
		"roles": func() (bool, error) {
			rows, err := roles.List()
			return hasID(rows, "r_cfp", func(r *model.Role) string { return r.ID }), err
		},
		"role assignments": func() (bool, error) {
			rows, err := NewRoleAssignmentRepository(gdb).ListByUser(user.ID)
			return len(rows) == 1 && rows[0].Role != nil && rows[0].Role.ID == "r_cfp", err
		},
		"access token": func() (bool, error) {
			tok, err := NewAccessTokenRepository(gdb).FindByHashOrToken("hash-cfp", "x")
			return tok != nil && tok.User != nil && tok.User.ID == user.ID, err
		},
		"public key": func() (bool, error) {
			pk, err := NewUserPublickeyRepository(gdb).FindByUserID(user.ID)
			return pk != nil && pk.KeyPEM == "PEM", err
		},
		"public key by keyId": func() (bool, error) {
			pk, err := NewUserPublickeyRepository(gdb).FindByKeyID(uri + "#main-key")
			return pk != nil, err
		},
		"extra public key": func() (bool, error) {
			pk, err := NewUserPublickeyExtraRepository(gdb).FindByUserAndKeyID(user.ID, uri+"#ed")
			return pk != nil, err
		},
		"instance": func() (bool, error) { i, err := NewInstanceRepository(gdb).FindByHost(host); return i != nil, err },
		"instances by host": func() (bool, error) {
			rows, err := NewCachedInstanceRepository(NewInstanceRepository(gdb)).FindInfoByHosts([]string{host})
			return len(rows) == 1, err
		},
		"antennas": func() (bool, error) {
			rows, err := NewAntennaRepository(gdb).ListAllActive()
			return hasID(rows, "a_cfp", func(a *model.Antenna) string { return a.ID }), err
		},
		"local emojis": func() (bool, error) {
			rows, err := emojis.ListLocal()
			return hasID(rows, "e_cfp", func(e *model.Emoji) string { return e.ID }), err
		},
		"emojis by key": func() (bool, error) {
			rows, err := emojis.FindManyByKeys([]model.EmojiKey{{Name: "cfp"}})
			return len(rows) == 1, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ok, err := read()
			require.NoError(t, err)
			assert.True(t, ok, "the row on the primary was not read")
		})
	}

	// 毎回 DB を引く一括の読み込みはレプリカのまま。
	rows, err := users.FindManyByIDs([]string{user.ID})
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func hasID[T any](rows []T, want string, id func(T) string) bool {
	for _, r := range rows {
		if id(r) == want {
			return true
		}
	}
	return false
}

// bulkUserRepo answers both bulk reads with one fixed user.
type bulkUserRepo struct{ UserRepository }

func (bulkUserRepo) FindManyByIDs([]string) ([]*model.User, error) {
	return []*model.User{{ID: "u1"}}, nil
}

func (bulkUserRepo) FindProfilesByUserIDs([]string) ([]*model.UserProfile, error) {
	return []*model.UserProfile{{UserID: "u1"}}, nil
}

// TestCachedUserRepository_BulkReadAfterInvalidationIsNotKept pins that a bulk
// read, which may come from a lagging replica, does not refill an entry that
// was invalidated a moment ago, and does once the allowance has passed.
func TestCachedUserRepository_BulkReadAfterInvalidationIsNotKept(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(c *CachedUserRepository, at time.Time)
		ago  time.Duration
		want int
	}{
		{"never invalidated", func(*CachedUserRepository, time.Time) {}, 0, 1},
		{"user just invalidated", func(c *CachedUserRepository, at time.Time) { c.invalidatedAt["u1"] = at }, time.Second, 0},
		{"user invalidated before the allowance", func(c *CachedUserRepository, at time.Time) { c.invalidatedAt["u1"] = at }, bulkWarmLagAllowance + time.Second, 1},
		{"all just dropped", func(c *CachedUserRepository, at time.Time) { c.allInvalidatedAt = at }, time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewCachedUserRepository(bulkUserRepo{})
			tc.mark(c, time.Now().Add(-tc.ago))
			users, err := c.FindManyByIDs([]string{"u1"})
			require.NoError(t, err)
			require.Len(t, users, 1, "the caller still gets the row")
			_, err = c.FindProfilesByUserIDs([]string{"u1"})
			require.NoError(t, err)
			assert.Len(t, c.users, tc.want)
			assert.Len(t, c.profiles, tc.want)
		})
	}
}
