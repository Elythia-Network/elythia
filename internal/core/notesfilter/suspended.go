package notesfilter

import "github.com/elythia-network/elythia/internal/model"

// ApplySuspended drops notes whose author is suspended, mirroring upstream
// QueryService.generateSuspendedUserQueryForNote (applied via
// generateBaseNoteFilteringQuery). It relies on the note's User relation being
// preloaded; notes without a loaded User are kept (the filter cannot evaluate
// suspension without the author row). Applies regardless of viewer, matching
// upstream which filters suspended authors for everyone (#1783).
//
// 退会したローカルの利用者も凍結と同じに落とす (model.User.HiddenFromNonModerators、
// #4385)。SQL の hiddenAuthorSQL と同じ条件。本人に加えて、返信先と引用元の
// 著者も見る (HasSuspendedAuthor)。
func ApplySuspended(notes []*model.Note) []*model.Note {
	out := make([]*model.Note, 0, len(notes))
	for _, n := range notes {
		// 返信先と引用元の著者も見る。SQL の applyTimelineFilter と同じ 3 author
		// で、見ないと活動中の利用者の返信や引用に、退会した利用者の本文が埋め込ま
		// れて出る (#4385)。
		if HasSuspendedAuthor(n, nil) {
			continue
		}
		out = append(out, n)
	}
	return out
}
