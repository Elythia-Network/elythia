package federation_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// TestProcess_CreateOfKnownNote pins who may publish a note that is already
// stored again: only its author, directly or through a relay.
func TestProcess_CreateOfKnownNote(t *testing.T) {
	const noteURI = "https://remote.example/notes/known"
	const alice, bob = "https://remote.example/users/alice", "https://remote.example/users/bob"
	create := func(actor string) []byte {
		return []byte(`{"type":"Create","actor":"` + actor + `","to":["https://www.w3.org/ns/activitystreams#Public"],
			"object":{"type":"Note","id":"` + noteURI + `","attributedTo":"` + actor + `","content":"hi"}}`)
	}
	for _, tc := range []struct {
		name, actor     string
		relay           bool
		fanout, antenna int
	}{
		{"author", bob, false, 1, 1},
		{"another actor", alice, false, 0, 0},
		{"author through a relay", bob, true, 1, 0},
		{"another actor through a relay", alice, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newFullProcessorDocs(t, relayAnnounceDocs())
				fetched := time.Now()
				for id, uri := range map[string]string{"alice1": alice, "bob1": bob} {
					require.NoError(t, env.userRepo.Create(&model.User{ID: id, Username: id, Host: strPtr("remote.example"), URI: &uri, LastFetchedAt: &fetched}))
				}
				text := "original"
				env.noteRepo.Notes["known1"] = &model.Note{ID: "known1", UserID: "bob1", UserHost: strPtr("remote.example"),
					URI: strPtr(noteURI), Text: &text, Visibility: model.NoteVisibilityPublic}
				fanout, antenna := newRecordingFanoutHook(), newRecordingAntennaHook()
				env.processor.SetFanoutHook(fanout)
				env.processor.SetAntennaHook(antenna)

				if tc.relay {
					relayURI := "https://relay.example/actor"
					env.processor.SetRelayActorChecker(&stubRelayActorChecker{relayActorURI: relayURI})
					require.NoError(t, env.processor.ProcessWithSigner(create(tc.actor), &model.User{ID: "relay1", URI: &relayURI}))
				} else {
					require.NoError(t, env.processor.Process(create(tc.actor)))
				}

				// hook は別の goroutine から呼ばれる。全部が終わるか止まるまで待つ。
				synctest.Wait()
				assert.Len(t, fanout.calls, tc.fanout)
				assert.Len(t, antenna.calls, tc.antenna)
				for range len(fanout.calls) {
					assert.Equal(t, recordingFanoutCall{noteID: "known1", author: "bob1"}, <-fanout.calls)
				}
				assert.Len(t, env.noteRepo.Notes, 1)
			})
		})
	}
}
