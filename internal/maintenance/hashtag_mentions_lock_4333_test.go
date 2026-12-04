package maintenance

import (
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRemoveHashtagMention_WaitsForConcurrentRecord runs the backfill's
// removal while a record of a new user for the same tag is half done (the
// tag row held FOR KEY SHARE and the user inserted, not committed). The
// removal must wait for the record instead of deadlocking with it, and then
// keep the tag row the new user uses (#4333).
func TestRemoveHashtagMention_WaitsForConcurrentRecord(t *testing.T) {
	seedBackfillUser(t, "hmdl_x")
	seedVisibilityNote(t, "hmdl_n1", "hmdl_x", model.NoteVisibilityFollowers, []string{"hmdltag"})
	seedHashtag(t, &model.Hashtag{ID: "hmdl_h", Name: "hmdltag",
		MentionedUserIds:      model.StringArray{"hmdl_x"},
		MentionedLocalUserIds: model.StringArray{"hmdl_x"},
	})

	// 記録 (internal/repository/hashtag.go の recordImpl) と同じ順に、途中まで進める。
	rec := testDB.Begin()
	require.NoError(t, rec.Error)
	defer rec.Rollback()
	var recPID int64
	require.NoError(t, rec.Raw(`SELECT pg_backend_pid()`).Scan(&recPID).Error)
	require.NoError(t, rec.Exec(`SELECT 1 FROM "hashtag" WHERE name = ? FOR KEY SHARE`, "hmdltag").Error)
	require.NoError(t, rec.Exec(`INSERT INTO "hashtag_user" ("hashtagName", "kind", "userId", "isLocal") VALUES (?, 0, ?, true)`, "hmdltag", "hmdl_y").Error)

	type result struct {
		removed, deleted int
		err              error
	}
	done := make(chan result, 1)
	go func() {
		removed, deleted, err := removeHashtagMention(testDB, "hmdl_x", "hmdltag")
		done <- result{removed, deleted, err}
	}()

	// 保守の処理が rec に待たされるまで待つ。pg_stat_activity は schema で絞れないので、
	// 並行に動く他のパッケージの待ちを拾わないよう、rec に待たされている接続だけを数える。
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int64
		require.NoError(t, testDB.Raw(`SELECT count(*) FROM pg_stat_activity WHERE ?::int = ANY(pg_blocking_pids(pid))`, recPID).Scan(&waiting).Error)
		if waiting > 0 {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("保守の処理が記録を待たずに終わった: %+v", r)
		default:
		}
		require.True(t, time.Now().Before(deadline), "保守の処理がロック待ちに入らない")
		time.Sleep(20 * time.Millisecond)
	}

	require.NoError(t, rec.Exec(`UPDATE "hashtag" SET "mentionedUsersCount" = "mentionedUsersCount" + 1,
		"mentionedLocalUsersCount" = "mentionedLocalUsersCount" + 1 WHERE name = ?`, "hmdltag").Error, "記録がデッドロックで落ちた")
	require.NoError(t, rec.Commit().Error)

	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("保守の処理が終わらない")
	}
	require.NoError(t, r.err, "保守の処理がデッドロックで落ちた")
	assert.Equal(t, 1, r.removed)
	assert.Equal(t, 0, r.deleted, "新しい利用者が使っているタグの行を消した")

	h, ok := hashtagByName(t, "hmdltag")
	require.True(t, ok)
	assert.Equal(t, []string{"hmdl_y"}, []string(h.MentionedUserIds))
	assert.Equal(t, 1, h.MentionedUsersCount)
	assert.Equal(t, 1, h.MentionedLocalUsersCount)
}
