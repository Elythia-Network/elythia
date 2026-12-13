package repository

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cleanupFederationError(t *testing.T, hosts ...string) {
	t.Helper()
	t.Cleanup(func() { testDB.Exec(`DELETE FROM "federation_error" WHERE "host" IN ?`, hosts) })
	require.NoError(t, testDB.Exec(`DELETE FROM "federation_error" WHERE "host" IN ?`, hosts).Error)
}

func fedErrIDs(rows []model.FederationError) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// 絞り込みはそれぞれ効き、新しい順(idの降順)に返す。sinceId だけなら古い順 (#4419)。
func TestFederationErrorRepository_ListFilters(t *testing.T) {
	repo := NewFederationErrorRepository(testDB)
	cleanupFederationError(t, "fe-a.example", "fe-b.example")
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	status := 401
	rows := []model.FederationError{
		{ID: "fe0000000001", CreatedAt: t0, LastSeenAt: t0, Count: 1, Direction: "inbound", Host: "fe-a.example",
			ActorURI: strp("https://fe-a.example/users/alice"), Reason: "signature_invalid", Message: "bad", Verified: true},
		{ID: "fe0000000002", CreatedAt: t0.Add(time.Minute), LastSeenAt: t0.Add(time.Minute), Count: 3, Direction: "outbound", Host: "fe-a.example",
			LocalUserID: strp("feuser1"), ActivityType: strp("Create"), ActivityID: strp("https://local.example/notes/1/activity"),
			Reason: "unauthorized", HTTPStatus: &status},
		{ID: "fe0000000003", CreatedAt: t0.Add(2 * time.Minute), LastSeenAt: t0.Add(2 * time.Minute), Count: 1, Direction: "key_fetch", Host: "fe-b.example",
			ActorURI: strp("https://fe-b.example/users/bob"), Reason: "key_fetch_failed"},
		{ID: "fe0000000004", CreatedAt: t0.Add(3 * time.Minute), LastSeenAt: t0.Add(3 * time.Minute), Count: 2, Direction: "inbound", Host: "fe-a.example",
			ActorURI: strp("https://fe-a.example/users/alice"), LocalUserID: strp("feuser1"), Reason: "digest_mismatch"},
	}
	require.NoError(t, repo.InsertFederationErrors(rows))
	require.NoError(t, repo.InsertFederationErrors(nil))

	list := func(f FederationErrorFilter) []string {
		t.Helper()
		if f.Limit == 0 {
			f.Limit = 10
		}
		if f.Host == "" && len(f.ActorURIs) == 0 && f.LocalUserID == "" {
			// 他のテストの行と混ざらないように、ホストのどちらかで絞る形だけを見る。
			t.Fatal("filter must narrow to this test's rows")
		}
		got, err := repo.List(f)
		require.NoError(t, err)
		return fedErrIDs(got)
	}

	assert.Equal(t, []string{"fe0000000004", "fe0000000002", "fe0000000001"}, list(FederationErrorFilter{Host: "fe-a.example"}), "新しい順")
	assert.Equal(t, []string{"fe0000000004", "fe0000000001"}, list(FederationErrorFilter{ActorURIs: []string{"https://fe-a.example/users/alice"}}))
	assert.Equal(t, []string{"fe0000000004", "fe0000000003", "fe0000000001"},
		list(FederationErrorFilter{ActorURIs: []string{"https://fe-a.example/users/alice", "https://fe-b.example/users/bob"}}), "どれかに一致")
	assert.Equal(t, []string{"fe0000000004", "fe0000000001"},
		list(FederationErrorFilter{ActorURIs: []string{"https://fe-a.example/users/alice", "bad\x00"}}), "列に入らない候補だけを落とす")
	assert.Empty(t, list(FederationErrorFilter{ActorURIs: []string{"bad\x00"}}), "全部落ちたら絞り込みを外さない")
	assert.Equal(t, []string{"fe0000000004", "fe0000000002"}, list(FederationErrorFilter{LocalUserID: "feuser1"}))
	assert.Equal(t, []string{"fe0000000002"}, list(FederationErrorFilter{Host: "fe-a.example", Direction: "outbound"}))
	assert.Equal(t, []string{"fe0000000001"}, list(FederationErrorFilter{Host: "fe-a.example", Reason: "signature_invalid"}))
	assert.Equal(t, []string{"fe0000000003"}, list(FederationErrorFilter{Host: "fe-b.example"}))
	assert.Equal(t, []string{"fe0000000002", "fe0000000001"}, list(FederationErrorFilter{Host: "fe-a.example", UntilID: "fe0000000004"}))
	assert.Equal(t, []string{"fe0000000002", "fe0000000004"}, list(FederationErrorFilter{Host: "fe-a.example", SinceID: "fe0000000001"}), "sinceId だけなら古い順")
	assert.Equal(t, []string{"fe0000000002"}, list(FederationErrorFilter{Host: "fe-a.example", SinceID: "fe0000000001", UntilID: "fe0000000004"}))
	assert.Equal(t, []string{"fe0000000004"}, list(FederationErrorFilter{Host: "fe-a.example", Limit: 1}))
	// 列に入らない値は、DB を落とさずに空の結果にする。
	assert.Empty(t, list(FederationErrorFilter{Host: "fe-a.example\x00"}))

	got, err := repo.List(FederationErrorFilter{Host: "fe-a.example", Direction: "outbound", Limit: 10})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, int64(3), got[0].Count)
	require.NotNil(t, got[0].HTTPStatus)
	assert.Equal(t, 401, *got[0].HTTPStatus)
	assert.Equal(t, "Create", *got[0].ActivityType)
	assert.Nil(t, got[0].ActorURI)
	assert.False(t, got[0].Verified)
	got, err = repo.List(FederationErrorFilter{Host: "fe-a.example", Reason: "signature_invalid", Limit: 10})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, got[0].Verified, "verified を残す")
}

// 利用者の鍵の keyId を、主鍵と追加の鍵の両方から引く (#4419)。
func TestFederationErrorRepository_KeyIDsOfUser(t *testing.T) {
	repo := NewFederationErrorRepository(testDB)
	t.Cleanup(func() {
		testDB.Exec(`DELETE FROM "user_publickey_extra" WHERE "userId" = 'fekeyuser'`)
		testDB.Exec(`DELETE FROM "user_publickey" WHERE "userId" = 'fekeyuser'`)
		testDB.Exec(`DELETE FROM "user" WHERE "id" = 'fekeyuser'`)
	})
	host := "fe-key.example"
	uri := "https://fe-key.example/users/k"
	require.NoError(t, testDB.Create(&model.User{ID: "fekeyuser", Username: "k", UsernameLower: "k", Host: &host, URI: &uri}).Error)
	require.NoError(t, testDB.Create(&model.UserPublickey{UserID: "fekeyuser", KeyID: uri + "/main-key", KeyPEM: "pem"}).Error)
	require.NoError(t, testDB.Create(&model.UserPublickeyExtra{UserID: "fekeyuser", KeyID: uri + "#ed25519-key", KeyPEM: "pem", Alg: model.AlgEd25519}).Error)
	ids, err := repo.KeyIDsOfUser("fekeyuser")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{uri + "/main-key", uri + "#ed25519-key"}, ids)
	ids, err = repo.KeyIDsOfUser("nobody")
	require.NoError(t, err)
	assert.Empty(t, ids)
	ids, err = repo.KeyIDsOfUser("bad\x00")
	require.NoError(t, err)
	assert.Empty(t, ids)
}

// 7日の掃除は、初めて起きた時刻が境より前の行だけを消す (#4419)。
func TestFederationErrorRepository_DeleteCreatedBefore(t *testing.T) {
	repo := NewFederationErrorRepository(testDB)
	cleanupFederationError(t, "fe-old.example")
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	require.NoError(t, repo.InsertFederationErrors([]model.FederationError{
		{ID: "feold0000001", CreatedAt: now.Add(-8 * 24 * time.Hour), LastSeenAt: now.Add(-8 * 24 * time.Hour), Count: 1, Direction: "inbound", Host: "fe-old.example", Reason: "date_skew"},
		{ID: "feold0000002", CreatedAt: now.Add(-6 * 24 * time.Hour), LastSeenAt: now.Add(-6 * 24 * time.Hour), Count: 1, Direction: "inbound", Host: "fe-old.example", Reason: "date_skew"},
	}))
	n, err := repo.DeleteCreatedBefore(now.Add(-7 * 24 * time.Hour))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(1))
	got, err := repo.List(FederationErrorFilter{Host: "fe-old.example", Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, []string{"feold0000002"}, fedErrIDs(got), "7日より新しい行は残す")
}

// 件数は絞り込みと時刻の下限を守り、行の数と回数の合計を返す (#4421)。
func TestFederationErrorRepository_Summarize(t *testing.T) {
	repo := NewFederationErrorRepository(testDB)
	cleanupFederationError(t, "fs-a.example", "fs-b.example")
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	alice := "https://fs-a.example/users/alice"
	require.NoError(t, repo.InsertFederationErrors([]model.FederationError{
		// 下限より古い行は数えない
		{ID: "fs0000000001", CreatedAt: t0.Add(-time.Minute), LastSeenAt: t0, Count: 100, Direction: "inbound", Host: "fs-a.example", ActorURI: &alice, Reason: "signature_invalid"},
		{ID: "fs0000000002", CreatedAt: t0, LastSeenAt: t0, Count: 4, Direction: "inbound", Host: "fs-a.example", ActorURI: &alice, Reason: "signature_invalid"},
		{ID: "fs0000000003", CreatedAt: t0.Add(time.Minute), LastSeenAt: t0, Count: 3, Direction: "outbound", Host: "fs-a.example", LocalUserID: strp("fsuser1"), Reason: "unauthorized"},
		{ID: "fs0000000004", CreatedAt: t0.Add(2 * time.Minute), LastSeenAt: t0, Count: 7, Direction: "key_fetch", Host: "fs-b.example", Reason: "key_fetch_failed"},
	}))
	sum := func(f FederationErrorFilter) FederationErrorSummary {
		t.Helper()
		got, err := repo.Summarize(f, t0)
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, FederationErrorSummary{Rows: 2, Failures: 7}, sum(FederationErrorFilter{Host: "fs-a.example"}))
	assert.Equal(t, FederationErrorSummary{Rows: 1, Failures: 4}, sum(FederationErrorFilter{ActorURIs: []string{alice}}))
	assert.Equal(t, FederationErrorSummary{Rows: 1, Failures: 3}, sum(FederationErrorFilter{LocalUserID: "fsuser1"}))
	assert.Equal(t, FederationErrorSummary{Rows: 1, Failures: 3}, sum(FederationErrorFilter{Host: "fs-a.example", Direction: "outbound"}))
	assert.Equal(t, FederationErrorSummary{Rows: 1, Failures: 7}, sum(FederationErrorFilter{Host: "fs-b.example", Reason: "key_fetch_failed"}))
	// カーソルと件数の上限は数え方に効かない
	assert.Equal(t, FederationErrorSummary{Rows: 2, Failures: 7}, sum(FederationErrorFilter{Host: "fs-a.example", UntilID: "fs0000000003", Limit: 1}))
	assert.Equal(t, FederationErrorSummary{Rows: 2, Failures: 7}, sum(FederationErrorFilter{Host: "fs-a.example", UntilID: "bad\x00"}), "列に入らないカーソルも数え方に効かない")
	// 一覧では、列に入らないカーソルは DB を落とさずに空の結果にする
	got, err := repo.List(FederationErrorFilter{Host: "fs-a.example", UntilID: "bad\x00", Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Equal(t, FederationErrorSummary{}, sum(FederationErrorFilter{Host: "fs-none.example"}), "一致しなければ 0")
	assert.Equal(t, FederationErrorSummary{}, sum(FederationErrorFilter{Host: "fs-a.example\x00"}), "列に入らない値は 0")
	assert.Equal(t, FederationErrorSummary{}, sum(FederationErrorFilter{ActorURIs: []string{"bad\x00"}}), "全部落ちたら絞り込みを外さない")
}
