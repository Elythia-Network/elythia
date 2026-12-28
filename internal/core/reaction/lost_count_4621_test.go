package reaction_test

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/reaction"
	"github.com/elythia-network/elythia/internal/model"
)

// lostCounts fails every increment.
type lostCounts struct{ reaction.ReactionCountWriter }

func (lostCounts) Increment(string, string, int) error { return assert.AnError }

// #4621: a count that is lost while adding, changing or removing a reaction is
// logged with what is needed to correct it, and the reaction still succeeds.
func TestService_LogsLostCounts(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	svc, repo, reactions, _, _ := newService(t)
	svc.SetCountWriter(lostCounts{})
	seedNote(repo, "n1", "author", model.NoteVisibilityPublic)
	viewer := &model.User{ID: "viewer"}
	step := func(want ...string) {
		t.Helper()
		for _, w := range want {
			assert.Contains(t, logs.String(), "note=n1 reaction="+w)
		}
		logs.Reset()
	}

	_, err := svc.Create(viewer, "n1", "👍")
	require.NoError(t, err)
	step("👍 delta=1")
	_, err = svc.Create(viewer, "n1", "🎉")
	require.NoError(t, err)
	step("👍 delta=-1", "🎉 delta=1")
	require.NoError(t, svc.Delete(viewer, "n1"))
	step("🎉 delta=-1")
	assert.Empty(t, reactions.Reactions)
}
