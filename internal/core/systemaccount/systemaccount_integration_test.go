package systemaccount_test

import (
	"os"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/core/systemaccount"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestFetch_PersistsExternallyReferencedFederationState(t *testing.T) {
	db, err := testutil.OpenTestDB()
	if err != nil {
		t.Skipf("PostgreSQL test DB unavailable: %v", err)
	}
	testutil.ApplyMigrations(db)
	const kind = "fedstate"
	const username = kind + ".actor"
	defer func() {
		db.Exec(`DELETE FROM "system_account" WHERE type = ?`, kind)
		db.Exec(`DELETE FROM "user_keypair_extra" WHERE "userId" IN (SELECT id FROM "user" WHERE "usernameLower" = ?)`, username)
		db.Exec(`DELETE FROM "user_keypair" WHERE "userId" IN (SELECT id FROM "user" WHERE "usernameLower" = ?)`, username)
		db.Exec(`DELETE FROM "user_profile" WHERE "userId" IN (SELECT id FROM "user" WHERE "usernameLower" = ?)`, username)
		db.Exec(`DELETE FROM "user" WHERE "usernameLower" = ?`, username)
	}()

	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	users := repository.NewUserRepository(db)
	svc := systemaccount.NewService(users, repository.NewUserKeypairRepository(db), repository.NewSystemAccountRepository(db), idGen)

	created, err := svc.Fetch(kind)
	require.NoError(t, err)
	persisted, err := users.FindByID(created.ID)
	require.NoError(t, err)
	require.Equal(t, model.FederationStatusOn, persisted.FederationStatus)
	require.NotNil(t, persisted.FederationEnabledAt)
	require.NotNil(t, persisted.FirstExternalReferenceAt)
	require.NotNil(t, persisted.FirstExternalReferenceReason)
	require.Equal(t, "system-account", *persisted.FirstExternalReferenceReason)
}

// 列の既定値が true なので、作った行が本当に false になっているかを DB で見る。
// 以前の版が true で作った行も、次の Fetch で直す。
func TestFetch_SystemAccountIsNotExplorable(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	users := repository.NewUserRepository(db)
	accounts := repository.NewSystemAccountRepository(db)
	svc := systemaccount.NewService(users, repository.NewUserKeypairRepository(db), accounts, idGen)
	explorable := func(userID string) bool {
		var u model.User
		require.NoError(t, db.First(&u, "id = ?", userID).Error)
		return u.IsExplorable
	}

	const kind = "explorable"
	t.Cleanup(func() { cleanupSystemAccountFixture(db, kind) })
	created, err := svc.Fetch(kind)
	require.NoError(t, err)
	require.False(t, created.IsExplorable)
	require.False(t, explorable(created.ID))

	require.NoError(t, db.Exec(`UPDATE "user" SET "isExplorable" = true WHERE id = ?`, created.ID).Error)
	repaired, err := svc.Fetch(kind)
	require.NoError(t, err)
	require.False(t, repaired.IsExplorable)
	require.False(t, explorable(created.ID))

	// TS 版が proxy として引き継いだ普通のアカウントは、本人の設定のまま。
	const adoptedKind = "explorable-adopted"
	adopted := createSystemAccountUser(t, db, idGen.Generate(time.Now()), "explorable_owner", model.FederationStatusOn)
	require.NoError(t, accounts.Create(&model.SystemAccount{ID: idGen.Generate(time.Now()), UserID: adopted.ID, Type: adoptedKind}))
	fetched, err := svc.Fetch(adoptedKind)
	require.NoError(t, err)
	require.True(t, fetched.IsExplorable)
	require.True(t, explorable(adopted.ID))
}

// 000211 は、以前の版が isExplorable = true で作ったシステムアカウントだけを直す。
// もう使われない種類 (relay など) は Fetch が呼ばれないので、migration で直す。
func TestMigration000211_SystemAccountsAreNotExplorable(t *testing.T) {
	db, err := testutil.OpenTestDB()
	require.NoError(t, err)
	testutil.ApplyMigrations(db)
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	accounts := repository.NewSystemAccountRepository(db)
	add := func(kind, username string) string {
		u := createSystemAccountUser(t, db, idGen.Generate(time.Now()), username, model.FederationStatusOn)
		if kind != "" {
			require.NoError(t, accounts.Create(&model.SystemAccount{ID: idGen.Generate(time.Now()), UserID: u.ID, Type: kind}))
		}
		return u.ID
	}
	own := add("mig211", "mig211.actor")
	adopted := add("mig211-adopted", "mig211_owner")
	ordinary := add("", "mig211_user")

	up, err := os.ReadFile("../../../migration/000211_system_account_not_explorable.up.sql")
	require.NoError(t, err)
	// 2 回流しても同じ結果になる。
	for range 2 {
		require.NoError(t, db.Exec(string(up)).Error)
		for userID, want := range map[string]bool{own: false, adopted: true, ordinary: true} {
			var u model.User
			require.NoError(t, db.First(&u, "id = ?", userID).Error)
			require.Equal(t, want, u.IsExplorable, u.Username)
		}
	}
}
