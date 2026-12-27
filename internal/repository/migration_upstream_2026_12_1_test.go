package repository

import (
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 000223 normalizes the colors stored before the API checked their form.
func TestMigration000223_NormalizesChannelColor(t *testing.T) {
	up := migrationSQL(t, "000223_normalize_channel_color.up.sql")
	want := map[string]string{
		"#aBc":        "#aaBBcc",
		"#12Ef90":     "#12Ef90",
		"#12345":      "#000000",
		"red":         "#000000",
		"":            "#000000",
		"#abc;x":      "#000000",
		"#abcdef\n":   "#000000",
		" #abcdef":    "#000000",
		"#abcdefabcd": "#000000",
	}
	ids := map[string]string{}
	for color := range want {
		id := "ch_m223_" + string(rune('a'+len(ids)))
		ids[color] = id
		require.NoError(t, testDB.Create(&model.Channel{ID: id, Name: id}).Error)
		defer testDB.Exec(`DELETE FROM "channel" WHERE id = ?`, id)
		require.NoError(t, testDB.Exec(`UPDATE "channel" SET "color" = ? WHERE id = ?`, color, id).Error)
	}
	// 2 回流しても変わらない
	for range 2 {
		require.NoError(t, testDB.Exec(up).Error)
		for color, id := range ids {
			var got string
			require.NoError(t, testDB.Raw(`SELECT "color" FROM "channel" WHERE id = ?`, id).Scan(&got).Error)
			assert.Equal(t, want[color], got, "%q", color)
		}
	}
}

// 000224 clears the temp secrets that are no longer needed and keeps the one of
// a user who is replacing a working second factor.
func TestMigration000224_ClearsUsedTempSecret(t *testing.T) {
	up := migrationSQL(t, "000224_clear_used_two_factor_temp_secret.up.sql")
	for _, tc := range []struct {
		id           string
		enabled      bool
		secret, temp any
		kept         bool
	}{
		{"u_m224_a", true, "S", "S", false},
		{"u_m224_b", false, nil, "T", false},
		{"u_m224_c", true, "S", "T", true},
	} {
		u := insertTestUser(t, tc.id, tc.id)
		defer cleanupUser(t, u.ID)
		require.NoError(t, testDB.Exec(`DELETE FROM "user_profile" WHERE "userId" = ?`, u.ID).Error)
		require.NoError(t, testDB.Create(&model.UserProfile{UserID: u.ID}).Error)
		require.NoError(t, testDB.Exec(`UPDATE "user_profile" SET "twoFactorEnabled" = ?, "twoFactorSecret" = ?, "twoFactorTempSecret" = ? WHERE "userId" = ?`,
			tc.enabled, tc.secret, tc.temp, u.ID).Error)
		require.NoError(t, testDB.Exec(up).Error)
		var p model.UserProfile
		require.NoError(t, testDB.Where(`"userId" = ?`, u.ID).First(&p).Error)
		assert.Equal(t, tc.kept, p.TwoFactorTempSecret != nil, tc.id)
		assert.Equal(t, tc.enabled, p.TwoFactorEnabled, tc.id)
	}
}
