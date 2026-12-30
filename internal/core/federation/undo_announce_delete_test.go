package federation_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/federation"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// deleteHookLog records which delete hook ran for which note, in order.
type deleteHookLog struct{ calls []string }

type (
	logChartHook        struct{ log *deleteHookLog }
	logTimelineHook     struct{ log *deleteHookLog }
	logStreamHook       struct{ log *deleteHookLog }
	logNotificationHook struct{ log *deleteHookLog }
)

func (h logChartHook) OnNoteDeleted(n *model.Note) {
	h.log.calls = append(h.log.calls, "chart "+n.ID)
}

func (h logTimelineHook) OnNoteDeleted(n *model.Note, author *model.User) {
	h.log.calls = append(h.log.calls, "timeline "+n.ID+" by "+author.ID)
}

func (h logStreamHook) OnNoteDeleted(n *model.Note, _ time.Time) {
	h.log.calls = append(h.log.calls, "stream "+n.ID)
}

// 通知は (リノート先の作者, リノートした人, リノート自身の id) で引く。
func (h logNotificationHook) OnNoteDeleted(n *model.Note) {
	h.log.calls = append(h.log.calls, "notification "+n.ID+" "+n.UserID+"->"+*n.RenoteUserID)
}

const (
	announceToUndoBody = `{
		"type": "Announce",
		"id": "https://remote.example/announces/a1",
		"actor": "https://remote.example/users/alice",
		"object": "https://example.com/notes/n1"
	}`
	undoOfAnnounceBody = `{
		"type": "Undo",
		"actor": "https://remote.example/users/alice",
		"object": {
			"type": "Announce",
			"id": "https://remote.example/announces/a1",
			"object": "https://example.com/notes/n1"
		}
	}`
)

// staleRenoteRepo keeps answering lookups with a renote that is already gone,
// like a concurrent delivery of the same Undo or a replica that lags.
type staleRenoteRepo struct {
	*testutil.MockNoteRepository
	stale *model.Note
}

func (r *staleRenoteRepo) FindByURI(uri string) (*model.Note, error) {
	if r.stale != nil && r.stale.URI != nil && *r.stale.URI == uri {
		return r.stale, nil
	}
	return r.MockNoteRepository.FindByURI(uri)
}

// 連合の Undo(Announce) も削除の共通処理を通り、後処理が 1 回ずつ走る (#4655)。
// 同じ Undo がもう一度届いても、行を消した 1 回分しか数えない。
func TestProcess_UndoAnnounceRunsTheDeleteHooksOnce(t *testing.T) {
	for _, tt := range []struct {
		name  string
		stale bool
	}{
		{name: "the second Undo finds no renote"},
		{name: "the second Undo still reads the removed renote", stale: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := newFullProcessor(t, aliceActor)
			env.noteRepo.Notes["n1"] = &model.Note{
				ID: "n1", UserID: "bob", Visibility: model.NoteVisibilityPublic, RenoteCount: 5,
			}
			repo := &staleRenoteRepo{MockNoteRepository: env.noteRepo}
			log := &deleteHookLog{}
			del := corenote.NewDeleteService(repo)
			del.SetChartHook(logChartHook{log})
			del.SetTimelineHook(logTimelineHook{log})
			del.SetNoteStreamHook(logStreamHook{log})
			del.SetNotificationHook(logNotificationHook{log})
			p := federation.NewProcessorNilDeps(env.resolver, nil, nil, del, env.userRepo, repo)

			require.NoError(t, p.Process([]byte(announceToUndoBody)))
			boost, err := env.noteRepo.FindByURI("https://remote.example/announces/a1")
			require.NoError(t, err)
			require.EqualValues(t, 6, env.noteRepo.Notes["n1"].RenoteCount)
			if tt.stale {
				repo.stale = boost
			}

			for range 2 {
				require.NoError(t, p.Process([]byte(undoOfAnnounceBody)))
				assert.NotContains(t, env.noteRepo.Notes, boost.ID)
				assert.Equal(t, []string{
					"chart " + boost.ID,
					"timeline " + boost.ID + " by " + boost.UserID,
					"stream " + boost.ID,
					"notification " + boost.ID + " " + boost.UserID + "->bob",
				}, log.calls)
				assert.EqualValues(t, 5, env.noteRepo.Notes["n1"].RenoteCount)
			}
		})
	}
}

// DeleteService の無い Processor でも、行を消して renoteCount を 1 回だけ引く。
func TestProcess_UndoAnnounceWithoutDeleteService(t *testing.T) {
	env := newFullProcessor(t, aliceActor)
	env.noteRepo.Notes["n1"] = &model.Note{
		ID: "n1", UserID: "bob", Visibility: model.NoteVisibilityPublic, RenoteCount: 5,
	}
	p := federation.NewProcessorNilDeps(env.resolver, nil, nil, nil, env.userRepo, env.noteRepo)
	require.NoError(t, p.Process([]byte(announceToUndoBody)))
	require.Len(t, env.noteRepo.Notes, 2)

	require.NoError(t, p.Process([]byte(undoOfAnnounceBody)))
	assert.Len(t, env.noteRepo.Notes, 1)
	assert.EqualValues(t, 5, env.noteRepo.Notes["n1"].RenoteCount)
}
