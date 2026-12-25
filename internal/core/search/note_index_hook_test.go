package search

import (
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
)

func TestNoteIndexHook_ForwardsCreatedDeleted(t *testing.T) {
	provider := &recordingProvider{}
	svc := NewService(provider)
	hook := NewNoteIndexHook(svc)

	hook.OnNoteCreated(&model.Note{ID: "n1"})
	hook.OnNoteDeleted(&model.Note{ID: "n1"})

	assert.Equal(t, 1, provider.indexCalls)
	assert.Equal(t, 1, provider.unindexCalls)
}

func TestNoteIndexHook_NilSafety(t *testing.T) {
	// nil receiver / nil service / nil note のいずれも panic を起こさず
	// 何もしないことを確認する。
	var hook *NoteIndexHook
	hook.OnNoteCreated(&model.Note{ID: "x"})
	hook.OnNoteDeleted(&model.Note{ID: "x"})

	hook = NewNoteIndexHook(nil)
	hook.OnNoteCreated(&model.Note{ID: "x"})
	hook.OnNoteDeleted(&model.Note{ID: "x"})

	hook = NewNoteIndexHook(NewService(&recordingProvider{}))
	hook.OnNoteCreated(nil)
	hook.OnNoteDeleted(nil)
}

func TestNoteIndexHook_OnNotesDeleted(t *testing.T) {
	provider := &recordingProvider{}
	hook := NewNoteIndexHook(NewService(provider))
	hook.OnNotesDeleted([]string{"n1", "n2"})
	hook.OnNotesDeleted(nil)
	assert.Equal(t, []string{"n1", "n2"}, provider.unindexedIDs)

	// 索引の失敗は呼び出し側へ返さない。
	provider.unindexErr = errors.New("down")
	hook.OnNotesDeleted([]string{"n3"})

	var nilHook *NoteIndexHook
	nilHook.OnNotesDeleted([]string{"x"})
	NewNoteIndexHook(nil).OnNotesDeleted([]string{"x"})
}
