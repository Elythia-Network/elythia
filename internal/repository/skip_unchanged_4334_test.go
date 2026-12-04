package repository

import (
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rowVersion returns the xmin of the rows the query selects, so a test can
// tell whether a statement rewrote them.
func rowVersion(t *testing.T, query string, args ...any) []string {
	t.Helper()
	var xmins []string
	require.NoError(t, testDB.Raw(query, args...).Scan(&xmins).Error)
	require.NotEmpty(t, xmins, "行が無い")
	return xmins
}

// TestUserPublickeyRepository_UpsertSkipsUnchanged checks that upserting the
// stored key again leaves the row as it is, and that a changed key is still
// written (#4334).
func TestUserPublickeyRepository_UpsertSkipsUnchanged(t *testing.T) {
	repo := NewUserPublickeyRepository(testDB)
	seedUser(t, "upk4334_u")
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "user_publickey" WHERE "userId" = ?`, "upk4334_u") })
	const q = `SELECT xmin::text FROM "user_publickey" WHERE "userId" = ?`

	require.NoError(t, repo.Upsert(&model.UserPublickey{UserID: "upk4334_u", KeyID: "k1", KeyPEM: "pem1"}))
	before := rowVersion(t, q, "upk4334_u")
	require.NoError(t, repo.Upsert(&model.UserPublickey{UserID: "upk4334_u", KeyID: "k1", KeyPEM: "pem1"}))
	assert.Equal(t, before, rowVersion(t, q, "upk4334_u"), "同じ鍵で行を書き直した")

	for _, pk := range []*model.UserPublickey{
		{UserID: "upk4334_u", KeyID: "k1", KeyPEM: "pem2"},
		{UserID: "upk4334_u", KeyID: "k2", KeyPEM: "pem2"},
	} {
		require.NoError(t, repo.Upsert(pk))
		got, err := repo.FindByUserID("upk4334_u")
		require.NoError(t, err)
		assert.Equal(t, pk.KeyID, got.KeyID)
		assert.Equal(t, pk.KeyPEM, got.KeyPEM)
	}
}

// TestUserPublickeyExtraRepository_UpsertSkipsUnchanged is the same check
// for user_publickey_extra (#4334).
func TestUserPublickeyExtraRepository_UpsertSkipsUnchanged(t *testing.T) {
	repo := NewUserPublickeyExtraRepository(testDB)
	seedUser(t, "upkx4334_u")
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "user_publickey_extra" WHERE "userId" = ?`, "upkx4334_u") })
	const q = `SELECT xmin::text FROM "user_publickey_extra" WHERE "userId" = ? AND "keyId" = ?`

	require.NoError(t, repo.Upsert(&model.UserPublickeyExtra{UserID: "upkx4334_u", KeyID: "k1", KeyPEM: "pem1", Alg: "ed25519"}))
	before := rowVersion(t, q, "upkx4334_u", "k1")
	require.NoError(t, repo.Upsert(&model.UserPublickeyExtra{UserID: "upkx4334_u", KeyID: "k1", KeyPEM: "pem1", Alg: "ed25519"}))
	assert.Equal(t, before, rowVersion(t, q, "upkx4334_u", "k1"), "同じ鍵で行を書き直した")

	for _, pk := range []*model.UserPublickeyExtra{
		{UserID: "upkx4334_u", KeyID: "k1", KeyPEM: "pem2", Alg: "ed25519"},
		{UserID: "upkx4334_u", KeyID: "k1", KeyPEM: "pem2", Alg: "rsa"},
	} {
		require.NoError(t, repo.Upsert(pk))
		got, err := repo.FindByUserAndKeyID("upkx4334_u", "k1")
		require.NoError(t, err)
		assert.Equal(t, pk.KeyPEM, got.KeyPEM)
		assert.Equal(t, pk.Alg, got.Alg)
	}
}

// TestUserNotePiningRepository_ReplaceByUserSkipsSamePins checks that
// replacing the pins with the same notes in the same order keeps the rows,
// and that a changed order, a removed pin or an added pin still replaces
// them (#4334).
func TestUserNotePiningRepository_ReplaceByUserSkipsSamePins(t *testing.T) {
	repo := NewUserNotePiningRepository(testDB)
	user := insertTestUser(t, "u_pin4334", "pin4334user")
	defer cleanupUser(t, user.ID)
	for _, id := range []string{"n_pin4334_1", "n_pin4334_2", "n_pin4334_3"} {
		insertTestNote(t, id, user.ID)
	}
	defer testDB.Exec(`DELETE FROM "note" WHERE "userId" = ?`, user.ID)
	defer testDB.Exec(`DELETE FROM "user_note_pining" WHERE "userId" = ?`, user.ID)
	pins := func(prefix string, noteIDs ...string) []*model.UserNotePining {
		out := make([]*model.UserNotePining, len(noteIDs))
		for i, n := range noteIDs {
			// 呼び出し側と同じく、前の要素ほど大きい id にする。
			out[i] = &model.UserNotePining{ID: prefix + string(rune('z'-i)), UserID: user.ID, NoteID: n}
		}
		return out
	}
	ids := func() []string {
		rows, err := repo.ListByUser(user.ID)
		require.NoError(t, err)
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID + "/" + r.NoteID
		}
		return out
	}

	require.NoError(t, repo.ReplaceByUser(user.ID, pins("pin4334a_", "n_pin4334_1", "n_pin4334_2")))
	first := ids()
	require.Equal(t, []string{"pin4334a_z/n_pin4334_1", "pin4334a_y/n_pin4334_2"}, first)

	require.NoError(t, repo.ReplaceByUser(user.ID, pins("pin4334b_", "n_pin4334_1", "n_pin4334_2")))
	assert.Equal(t, first, ids(), "同じピン留めを入れ直した")

	require.NoError(t, repo.ReplaceByUser(user.ID, pins("pin4334c_", "n_pin4334_2", "n_pin4334_1")))
	assert.Equal(t, []string{"pin4334c_z/n_pin4334_2", "pin4334c_y/n_pin4334_1"}, ids(), "並びが変わったら入れ直す")

	require.NoError(t, repo.ReplaceByUser(user.ID, pins("pin4334d_", "n_pin4334_2")))
	assert.Equal(t, []string{"pin4334d_z/n_pin4334_2"}, ids(), "外したピンを残さない")

	require.NoError(t, repo.ReplaceByUser(user.ID, pins("pin4334e_", "n_pin4334_2", "n_pin4334_3")))
	assert.Equal(t, []string{"pin4334e_z/n_pin4334_2", "pin4334e_y/n_pin4334_3"}, ids(), "足したピンを入れる")

	require.NoError(t, repo.ReplaceByUser(user.ID, nil))
	assert.Empty(t, ids())
	require.NoError(t, repo.ReplaceByUser(user.ID, nil), "空のまま空で置き換えても失敗しない")
}
