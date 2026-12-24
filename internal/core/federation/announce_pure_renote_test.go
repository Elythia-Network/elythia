package federation_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// An Announce whose target is a pure renote is dropped, as upstream's
// announceNote does; a quote is still renoted.
func TestProcess_AnnounceOfPureRenoteIsSkipped(t *testing.T) {
	const public = `["https://www.w3.org/ns/activitystreams#Public"]`
	text := "quoted"
	for _, tc := range []struct {
		name    string
		text    *string
		renoted bool
	}{
		{"pure renote", nil, false},
		{"quote", &text, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newFullProcessor(t, aliceActor)
			hook := newRecordingNoteChartHook()
			env.processor.SetNoteChartHook(hook)
			seedAnnouncer(env)
			seedOwnNote(env, "bob", model.NoteVisibilityPublic)
			orig := "orig"
			env.noteRepo.Notes["own"].RenoteID = &orig
			env.noteRepo.Notes["own"].Text = tc.text

			require.NoError(t, env.processor.Process(selfAnnounceBody("renote-"+tc.name, public, `[]`)))

			if tc.renoted {
				renote := env.noteRepo.Notes[hook.waitForOne(t)]
				require.NotNil(t, renote)
				require.NotNil(t, renote.RenoteID)
				assert.Equal(t, "own", *renote.RenoteID)
				return
			}
			for id, n := range env.noteRepo.Notes {
				if id == "own" {
					continue
				}
				assert.Nil(t, n.RenoteID, "a pure renote must not be renoted")
			}
		})
	}
}
