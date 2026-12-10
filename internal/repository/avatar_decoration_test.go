package repository

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cleanupAvatarDeco(t *testing.T, id string) {
	t.Helper()
	testDB.Exec(`DELETE FROM "avatar_decoration" WHERE id = ?`, id)
}

func TestAvatarDecorationRepository_CRUD(t *testing.T) {
	repo := NewAvatarDecorationRepository(testDB)

	d := &model.AvatarDecoration{
		ID:      "ad_1",
		Name:    "deco",
		URL:     "https://example.com/d.png",
		RoleIDs: model.StringArray{"role1"},
	}
	require.NoError(t, repo.Create(d))
	defer cleanupAvatarDeco(t, d.ID)

	got, err := repo.FindByID(d.ID)
	require.NoError(t, err)
	assert.Equal(t, "deco", got.Name)

	_, err = repo.FindByID("ghost")
	assert.Error(t, err)

	rows, err := repo.List()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(rows), 1)

	now := time.Now()
	require.NoError(t, repo.UpdateFields(d.ID, map[string]any{
		"name":      "renamed",
		"updatedAt": now,
	}))
	got, err = repo.FindByID(d.ID)
	require.NoError(t, err)
	assert.Equal(t, "renamed", got.Name)
	require.NotNil(t, got.UpdatedAt)

	// empty fields は no-op
	require.NoError(t, repo.UpdateFields(d.ID, map[string]any{}))

	require.NoError(t, repo.Delete(d.ID))
	_, err = repo.FindByID(d.ID)
	assert.Error(t, err)
}

// LocalUserIDsWearing finds the local, not deleted users whose
// avatarDecorations has an element with one of the ids (#4262). A remote or
// deleted user, and an id that only appears in another field, do not count.
func TestAvatarDecorationRepository_LocalUserIDsWearing(t *testing.T) {
	repo := NewAvatarDecorationRepository(testDB).(AvatarDecorationWearerFinder)
	set := func(id, decorations string, extra string) {
		seedUser(t, id)
		require.NoError(t, testDB.Exec(`UPDATE "user" SET "avatarDecorations" = ?::jsonb`+extra+` WHERE id = ?`, decorations, id).Error)
	}
	set("adw_alice", `[{"id":"emoji1","emojiName":"blob","angle":0}]`, "")
	set("adw_bob", `[{"id":"deco1"},{"id":"emoji2","emojiName":"cat"}]`, "")
	set("adw_carol", `[{"id":"other","emojiName":"emoji1"}]`, "")
	set("adw_remote", `[{"id":"emoji1","emojiName":"blob"}]`, `, host = 'remote.example'`)
	set("adw_deleted", `[{"id":"emoji1","emojiName":"blob"}]`, `, "isDeleted" = true`)
	set("adw_none", `[]`, "")

	got, err := repo.LocalUserIDsWearing([]string{"emoji1", "emoji2"})
	require.NoError(t, err)
	assert.Equal(t, []string{"adw_alice", "adw_bob"}, got)

	got, err = repo.LocalUserIDsWearing([]string{"emoji2"})
	require.NoError(t, err)
	assert.Equal(t, []string{"adw_bob"}, got)

	got, err = repo.LocalUserIDsWearing(nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}
