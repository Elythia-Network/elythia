package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

// The retention period holds under every id method: with a cutoff made by the
// method's own generator, a note younger than the period stays and an older
// one goes.
//
// 期限を aidx の形に固定して作っていたころは、meid / objectid / ulid の ID が
// どれも期限より前に並び、作ったばかりのノートまで消えた。
func TestNoteRepository_DeleteExpiredRemoteNotesAfter_EveryIDMethod(t *testing.T) {
	nr := NewNoteRepository(testDB)
	host := "idmethod.example"
	u := &model.User{
		ID: "idm_remote", Username: "idm_remote", UsernameLower: "idm_remote",
		Host: &host, AvatarDecorations: datatypes.JSON([]byte("[]")),
	}
	require.NoError(t, testDB.Create(u).Error)
	defer cleanupUser(t, u.ID)

	const expiryDays = 30
	day := 24 * time.Hour
	now := time.Now()
	for _, method := range []string{"aid", "aidx", "meid", "meidg", "objectid", "ulid"} {
		t.Run(method, func(t *testing.T) {
			gen, err := id.NewGenerator(method)
			require.NoError(t, err)
			newNote := func(at time.Time) string {
				t.Helper()
				n := &model.Note{
					ID: gen.Generate(at), UserID: u.ID, UserHost: &host,
					Visibility: model.NoteVisibilityPublic, Reactions: datatypes.JSON([]byte("{}")),
				}
				require.NoError(t, nr.Create(n))
				t.Cleanup(func() { cleanupNote(t, n.ID) })
				return n.ID
			}
			expired := newNote(now.Add(-(expiryDays + 1) * day))
			kept := newNote(now.Add(-(expiryDays - 1) * day))
			fresh := newNote(now)
			exists := func(noteID string) bool {
				var n int64
				require.NoError(t, testDB.Model(&model.Note{}).Where("id = ?", noteID).Count(&n).Error)
				return n == 1
			}

			// 期限の ID が無ければ、何も消さない。問い合わせもしない
			// (取り消し済みの接続でもエラーにならない)。
			_, _, _, err = NewNoteRepository(cancelledDB(t)).DeleteExpiredRemoteNotesAfter("", 100, "")
			require.NoError(t, err)
			deleted, scanned, last, err := nr.DeleteExpiredRemoteNotesAfter("", 100, "")
			require.NoError(t, err)
			assert.Zero(t, deleted)
			assert.Zero(t, scanned)
			assert.Empty(t, last)
			require.True(t, exists(expired))

			cutoff := gen.Generate(now.Add(-expiryDays * day))
			_, _, _, err = nr.DeleteExpiredRemoteNotesAfter(cutoff, 100, "")
			require.NoError(t, err)
			assert.False(t, exists(expired), "a note older than the period is removed")
			assert.True(t, exists(kept), "a note younger than the period stays")
			assert.True(t, exists(fresh), "a note made just now stays")
		})
	}
}
