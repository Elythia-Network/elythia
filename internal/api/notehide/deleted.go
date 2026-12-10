package notehide

import (
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/entity"
	"github.com/elythia-network/elythia/internal/model"
)

// HideDeletedLocalEmbeds blanks the reply and renote embeds of packed whose
// author is a local user who deleted their account (#4385). n is the note
// packed was built from. Callers skip it for moderators.
//
// 埋め込み先のノートを残したまま本文だけ伏せる。退会していない人の引用や返信まで
// 無いものとして扱うと、その人のノートが見えなくなる。
func HideDeletedLocalEmbeds(n *model.Note, packed *entity.NoteEntity) {
	if n == nil || packed == nil {
		return
	}
	if n.Reply != nil && packed.Reply != nil && notesfilter.IsDeletedLocalAuthor(n.Reply.User) {
		entity.HideNoteEntity(packed.Reply)
	}
	if n.Renote != nil && packed.Renote != nil && notesfilter.IsDeletedLocalAuthor(n.Renote.User) {
		entity.HideNoteEntity(packed.Renote)
	}
}
