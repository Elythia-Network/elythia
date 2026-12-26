package federation_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreblocking "github.com/elythia-network/elythia/internal/core/blocking"
	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type failingBlockingRepo struct {
	*testutil.MockBlockingRepository
	err error
}

func (r *failingBlockingRepo) Exists(blockerID, blockeeID string) (bool, error) {
	if r.err != nil {
		return false, r.err
	}
	return r.MockBlockingRepository.Exists(blockerID, blockeeID)
}

// newBlockingEnv is a processor whose blocking service knows the pair
// blocker -> alice1 (none when blocker is empty) or always fails with err.
func newBlockingEnv(t *testing.T, blocker string, err error) *fullProcessorEnv {
	t.Helper()
	env := newFullProcessor(t, aliceActor)
	repo := &failingBlockingRepo{MockBlockingRepository: testutil.NewMockBlockingRepository(), err: err}
	if blocker != "" {
		require.NoError(t, repo.Create(&model.Blocking{ID: "b1", BlockerID: blocker, BlockeeID: "alice1"}))
	}
	idGen, _ := id.NewGenerator("aidx")
	svc := coreblocking.NewService(env.userRepo, repo, idGen, nil, nil, nil, nil)
	env.processor.SetBlockingServiceForTest(svc)
	env.resolver.SetBlockChecker(svc)
	seedAnnouncer(env)
	env.userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob", UsernameLower: "bob"}
	text := "local"
	env.noteRepo.Notes["local1"] = &model.Note{ID: "local1", UserID: "bob", Text: &text, Visibility: model.NoteVisibilityPublic}
	return env
}

func findRenote(env *fullProcessorEnv, target string) *model.Note {
	for _, n := range env.noteRepo.Notes {
		if n.RenoteID != nil && *n.RenoteID == target {
			return n
		}
	}
	return nil
}

// 投稿者にブロックされている利用者のリノートは、Announce でも、リノートだけの Create でも
// 作らない。本文のある引用は本家と同じく受ける。判定できなければ再試行に任せる。
func TestProcess_RenoteFromBlockedUser(t *testing.T) {
	const target = "https://example.com/notes/local1"
	create := func(extra string) string {
		return `{"type":"Create","actor":"https://remote.example/users/alice","object":{
			"id":"https://remote.example/notes/q1","type":"Note","attributedTo":"https://remote.example/users/alice",
			"to":["https://www.w3.org/ns/activitystreams#Public"],"_misskey_quote":"` + target + `"` + extra + `}}`
	}
	announce := string(announceBody("https://remote.example/announces/b1", target))
	down := errors.New("db down")
	for _, tc := range []struct {
		name    string
		body    string
		blocker string
		err     error
		renoted bool
	}{
		{"announce, not blocked", announce, "", nil, true},
		{"announce, blocked by the author", announce, "bob", nil, false},
		{"announce, blocked by someone else", announce, "carol", nil, true},
		{"announce, cannot be checked", announce, "", down, false},
		{"bare create, not blocked", create(""), "", nil, true},
		{"bare create, blocked by the author", create(""), "bob", nil, false},
		{"bare create, cannot be checked", create(""), "", down, false},
		{"quote with text, blocked by the author", create(`,"content":"hi"`), "bob", nil, true},
		{"quote with a poll, blocked by the author", create(`,"oneOf":[{"type":"Note","name":"a"},{"type":"Note","name":"b"}]`), "bob", nil, true},
		{"bare create with an unusable attachment, blocked by the author", create(`,"attachment":[{"type":"Link","href":"https://remote.example/a"}]`), "bob", nil, false},
		{"quote with a file, blocked by the author", create(`,"attachment":[{"type":"Document","mediaType":"image/png","url":"https://remote.example/a.png"}]`), "bob", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newBlockingEnv(t, tc.blocker, tc.err)
			err := env.processor.Process([]byte(tc.body))
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.renoted, findRenote(env, "local1") != nil)
		})
	}
}

// ブロックの行はローカルの投稿者の分しか無いので、それ以外では引かない。
func TestProcess_AnnounceOfRemoteNoteDoesNotCheckBlocking(t *testing.T) {
	env := newBlockingEnv(t, "", errors.New("must not be asked"))
	seedOwnNote(env, "carol", model.NoteVisibilityPublic)
	require.NoError(t, env.processor.Process(selfAnnounceBody("remote", `["https://www.w3.org/ns/activitystreams#Public"]`, `[]`)))
	assert.NotNil(t, findRenote(env, "own"))
}

// 凍結した投稿者のノートは、他人のリノートから辿っても取り込まない。
func TestProcess_AnnounceOfSuspendedAuthorsNoteIsNotIngested(t *testing.T) {
	env, targetURI, _ := newAnnounceTargetEnv(t)
	uri, host := "https://remote.example/users/bob", "remote.example"
	env.userRepo.Users["bob1"] = &model.User{ID: "bob1", Username: "bob", URI: &uri, Host: &host, IsSuspended: true}

	require.NoError(t, env.processor.Process(announceBody("https://remote.example/announces/s1", targetURI)), "not retried")
	assert.Empty(t, env.noteRepo.Notes)
}

// 凍結した投稿者の引用は外して、引用した側の投稿は取り込む。
func TestProcess_QuoteOfSuspendedAuthorIsDropped(t *testing.T) {
	env, targetURI, _ := newAnnounceTargetEnv(t)
	uri, host := "https://remote.example/users/bob", "remote.example"
	env.userRepo.Users["bob1"] = &model.User{ID: "bob1", Username: "bob", URI: &uri, Host: &host, IsSuspended: true}
	require.NoError(t, env.processor.Process([]byte(`{"type":"Create","actor":"https://remote.example/users/alice","object":{
		"id":"https://remote.example/notes/q2","type":"Note","attributedTo":"https://remote.example/users/alice","content":"look",
		"to":["https://www.w3.org/ns/activitystreams#Public"],"_misskey_quote":"`+targetURI+`"}}`)))
	require.Len(t, env.noteRepo.Notes, 1)
	for _, n := range env.noteRepo.Notes {
		assert.Nil(t, n.RenoteID)
	}
}

// リレーから届いた投稿でも同じ。
func TestResolveNoteEphemeral_SuspendedAuthor(t *testing.T) {
	r, sink, _, userRepo := ephResolverDocs(t, map[string]string{"https://remote.example/notes/1": `{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id": "https://remote.example/notes/1", "type": "Note",
		"attributedTo": "https://remote.example/users/alice", "content": "x",
		"to": ["https://www.w3.org/ns/activitystreams#Public"]
	}`})
	uri, host := "https://remote.example/users/alice", "remote.example"
	userRepo.Users["a1"] = &model.User{ID: "a1", Username: "alice", URI: &uri, Host: &host, IsSuspended: true}
	_, err := r.ResolveNoteEphemeral("https://remote.example/notes/1")
	require.ErrorIs(t, err, federation.ErrAuthorSuspended)
	assert.Empty(t, sink.notes)
}

// 取り込めないと決まっている投稿のピン留めは、再試行させずに捨てる。
func TestProcess_AddOfSuspendedAuthorsNoteIsNotRetried(t *testing.T) {
	env, targetURI, _ := newAnnounceTargetEnv(t)
	env.processor.SetPinningRepo(testutil.NewMockUserNotePiningRepository(), nil)
	uri, host, featured := "https://remote.example/users/bob", "remote.example", "https://remote.example/users/alice/featured"
	env.userRepo.Users["bob1"] = &model.User{ID: "bob1", Username: "bob", URI: &uri, Host: &host, IsSuspended: true}
	seedAnnouncer(env)
	env.userRepo.Users["alice1"].Featured = &featured
	require.NoError(t, env.processor.Process([]byte(`{"type":"Add","actor":"https://remote.example/users/alice","object":"`+targetURI+`","target":"`+featured+`"}`)))
	assert.Empty(t, env.noteRepo.Notes)
}
