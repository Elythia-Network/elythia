package repository

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/require"
)

// TestMigration000152_ClearsChannelNoteUnread checks that migration 000152
// empties channel_note_unread (#4328).
//
// 通常のmigrationの適用は行の無いschemaに流すので、消す処理そのものを
// 確かめるものが無い。行を入れてからファイルを流す。表は残す決まりなので、
// 流した後も表があることを確かめる。
func TestMigration000152_ClearsChannelNoteUnread(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "migration", "000152_clear_channel_note_unread.up.sql"))
	require.NoError(t, err)
	up := string(b)
	// 空振りを許さない。ファイル名を変えたり中身を空にしたときに、何も流さず
	// 緑になるのを防ぐ。
	require.Contains(t, up, `"channel_note_unread"`)

	reader := insertTestUser(t, "cnum_rd", "cnumrd")
	defer cleanupUser(t, reader.ID)
	author := insertTestUser(t, "cnum_au", "cnumau")
	defer cleanupUser(t, author.ID)
	ownerID := author.ID
	ch := newTestChannel("cnu_mig_ch", "c", &ownerID)
	require.NoError(t, testDB.Create(ch).Error)
	defer cleanupChannel(t, ch.ID)
	note := &model.Note{ID: "cnu_mig_note", UserID: author.ID, Visibility: "public", ChannelID: &ch.ID}
	require.NoError(t, testDB.Create(note).Error)
	defer testDB.Exec(`DELETE FROM "note" WHERE id = ?`, note.ID)
	require.NoError(t, testDB.Exec(
		`INSERT INTO "channel_note_unread" ("id", "userId", "channelId", "noteId") VALUES ('cnu_mig_row', ?, ?, ?)`,
		reader.ID, ch.ID, note.ID).Error)
	defer testDB.Exec(`DELETE FROM "channel_note_unread" WHERE id = 'cnu_mig_row'`)

	var before int64
	require.NoError(t, testDB.Raw(`SELECT count(*) FROM "channel_note_unread"`).Scan(&before).Error)
	require.Positive(t, before)

	require.NoError(t, testDB.Exec(up).Error)

	var after int64
	require.NoError(t, testDB.Raw(`SELECT count(*) FROM "channel_note_unread"`).Scan(&after).Error)
	require.Zero(t, after)
	var exists bool
	require.NoError(t, testDB.Raw(
		`SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'channel_note_unread')`,
	).Scan(&exists).Error)
	require.True(t, exists, "the table itself stays")
}
