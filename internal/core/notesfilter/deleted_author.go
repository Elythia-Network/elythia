package notesfilter

import "github.com/elythia-network/elythia/internal/model"

// IsDeletedLocalAuthor reports whether u is a local user who deleted their own
// account.
//
// 退会したローカルの利用者は、canPurgeAccount が false なら行もノートも残る
// (#3207)。凍結の印も同時に立つので、凍結の絞り込みを掛けている一覧からは既に
// 消えている。この判定は、凍結した利用者のノートを本家と同じく見せている経路
// (ID を指定して引く経路、users/notes など) で、退会した利用者のノートだけを
// モデレーター以外から隠すのに使う。
func IsDeletedLocalAuthor(u *model.User) bool {
	return u != nil && u.IsDeleted && u.IsLocal()
}

// HasDeletedLocalAuthor reports whether the note itself, its reply target, or
// its renote target was written by a local user who deleted their account.
//
// 対象は HasSuspendedAuthor と同じ 3 author。relation が未取得 (nil) の author
// は退会していないものとして扱う。
func HasDeletedLocalAuthor(n *model.Note) bool {
	if n == nil {
		return false
	}
	return deletedLocalAuthorOf(n) || deletedLocalAuthorOf(n.Reply) || deletedLocalAuthorOf(n.Renote)
}

func deletedLocalAuthorOf(n *model.Note) bool {
	return n != nil && IsDeletedLocalAuthor(n.User)
}

// ApplyDeletedLocalAuthors drops notes for which HasDeletedLocalAuthor holds.
// Callers skip it for moderators, who may still read retained notes.
func ApplyDeletedLocalAuthors(notes []*model.Note) []*model.Note {
	out := notes[:0:0]
	for _, n := range notes {
		if HasDeletedLocalAuthor(n) {
			continue
		}
		out = append(out, n)
	}
	return out
}
