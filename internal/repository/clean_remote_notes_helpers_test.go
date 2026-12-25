package repository

import (
	"time"

	"github.com/elythia-network/elythia/internal/misc/id"
)

// aidxCutoffID returns the smallest aidx id at t.
//
// このパッケージのテストの fixture は、aidx の形の ID (先頭 8 文字が時刻) を
// 手で書いている。
func aidxCutoffID(t time.Time) string {
	return id.AidxCutoffPrefix(t)
}

// remoteNotesCutoffDaysAgo is the aidx cutoff for notes older than days.
func remoteNotesCutoffDaysAgo(days int) string {
	return aidxCutoffID(time.Now().Add(-time.Duration(days) * 24 * time.Hour))
}

// deleteExpiredRemoteNotes runs one batch from the beginning with an aidx
// cutoff of expiryDays ago.
func deleteExpiredRemoteNotes(nr NoteRepository, expiryDays, batchSize int) (int64, error) {
	deleted, _, _, err := nr.DeleteExpiredRemoteNotesAfter(remoteNotesCutoffDaysAgo(expiryDays), batchSize, "")
	return int64(len(deleted)), err
}
