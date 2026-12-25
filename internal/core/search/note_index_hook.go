package search

import (
	"log/slog"

	"github.com/elythia-network/elythia/internal/model"
)

// NoteIndexHook adapts core/search.Service to the note.IndexHook interface
// expected by core/note.CreateService and core/note.DeleteService. It
// forwards Created / Deleted events to the wrapped Service so the
// configured Provider can update its full-text index.
//
// All operations are best-effort: errors returned by the provider are
// silently dropped because note creation / deletion must not fail because of
// a search-index hiccup.  Real backends are expected to log internally.
type NoteIndexHook struct {
	svc *Service
}

// NewNoteIndexHook builds a new adapter around the given Service.
func NewNoteIndexHook(svc *Service) *NoteIndexHook {
	return &NoteIndexHook{svc: svc}
}

// OnNoteCreated forwards to Service.IndexNote, dropping any error.
func (h *NoteIndexHook) OnNoteCreated(n *model.Note) {
	if h == nil || h.svc == nil || n == nil {
		return
	}
	_ = h.svc.IndexNote(n)
}

// OnNoteDeleted forwards to Service.UnindexNote, dropping any error.
func (h *NoteIndexHook) OnNoteDeleted(n *model.Note) {
	if h == nil || h.svc == nil || n == nil {
		return
	}
	_ = h.svc.UnindexNote(n)
}

// OnNotesDeleted removes the notes with the given ids from the index. It is
// for the jobs that delete rows in bulk without going through DeleteService.
//
// 失敗してもジョブは止めない。行はもう無く、再試行しても同じ id は二度と
// 渡ってこないので、索引に残ったことが分かるようログに書く。
func (h *NoteIndexHook) OnNotesDeleted(ids []string) {
	if h == nil || h.svc == nil || len(ids) == 0 {
		return
	}
	if err := h.svc.UnindexNotes(ids); err != nil {
		slog.Warn("search: cannot remove deleted notes from the index", "count", len(ids), "firstId", ids[0], "err", err)
	}
}
