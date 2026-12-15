package federation_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/model"
)

// unrelatedPolicy is meta.rejectUnrelatedNotes for the tests (#4433).
type unrelatedPolicy bool

func (p unrelatedPolicy) RejectUnrelatedNotes() bool { return bool(p) }

const unrelatedNoteURI = "https://remote.example/notes/u1"

// newUnrelatedEnv returns a processor that drops unrelated notes, with the
// remote author alice, the local user bob and bob's note n-local, and the
// remote user carol and carol's note carol-note already known.
func newUnrelatedEnv(t *testing.T) *fullProcessorEnv {
	t.Helper()
	env := newFullProcessor(t, aliceActor)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	host := "remote.example"
	str := func(s string) *string { return &s }
	env.userRepo.Users["alice"] = &model.User{ID: "alice", Username: "alice", UsernameLower: "alice", Host: &host,
		URI: str("https://remote.example/users/alice"), Inbox: str("https://remote.example/users/alice/inbox")}
	env.userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob", UsernameLower: "bob"}
	env.userRepo.Users["sus"] = &model.User{ID: "sus", Username: "sus", UsernameLower: "sus", IsSuspended: true}
	env.userRepo.Users["gone"] = &model.User{ID: "gone", Username: "gone", UsernameLower: "gone", IsDeleted: true}
	env.userRepo.Users["carol"] = &model.User{ID: "carol", Username: "carol", UsernameLower: "carol", Host: &host,
		URI: str("https://remote.example/users/carol")}
	env.noteRepo.Notes["n-local"] = &model.Note{ID: "n-local", UserID: "bob", Visibility: model.NoteVisibilityPublic}
	env.noteRepo.Notes["carol-note"] = &model.Note{ID: "carol-note", UserID: "carol", UserHost: &host,
		URI: str("https://remote.example/notes/carol"), Visibility: model.NoteVisibilityPublic}
	return env
}

const publicTo = `"to": ["https://www.w3.org/ns/activitystreams#Public"]`

// createWith returns a Create of alice's note with the given fields (to, cc,
// tag, ...) in the note. With no "to", the note is public.
func createWith(extra string) []byte {
	if !strings.Contains(extra, `"to"`) {
		if extra != "" {
			extra = publicTo + "," + extra
		} else {
			extra = publicTo
		}
	}
	return []byte(`{
		"type": "Create",
		"actor": "https://remote.example/users/alice",
		"object": {
			"id": "` + unrelatedNoteURI + `",
			"type": "Note",
			"attributedTo": "https://remote.example/users/alice",
			"content": "hi",
			` + extra + `
		}
	}`)
}

// followersTo addresses a note to alice's followers and to the given URIs (a
// non-public note, whose recipients count).
func followersTo(uris ...string) string {
	all := append([]string{"https://remote.example/users/alice/followers"}, uris...)
	return `"to": ["` + strings.Join(all, `","`) + `"]`
}

func stored(env *fullProcessorEnv) bool {
	_, err := env.noteRepo.FindByURI(unrelatedNoteURI)
	return err == nil
}

// フォロー関係も宛先も無いサーバーから届いた投稿は、取り込まずに捨てる (#4433)。
// 関係のあるもの (フォロー・申請中、宛先・メンション、リプライ、引用) は取り込む。
func TestProcess_CreateDropsUnrelatedNotes(t *testing.T) {
	cases := []struct {
		name    string
		extra   string
		setup   func(env *fullProcessorEnv)
		related bool
	}{
		{name: "no relation", related: false},
		{name: "author followed by a local user", setup: func(env *fullProcessorEnv) {
			env.userRepo.FollowedByLocal = map[string]bool{"alice": true}
		}, related: true},
		{name: "non-public note addressed to a local user", extra: followersTo("https://example.com/users/bob"), related: true},
		{name: "non-public note cc'ing a local user", extra: followersTo() + `, "cc": ["https://example.com/users/bob"]`, related: true},
		{name: "direct note to a local user", extra: `"to": ["https://example.com/users/bob"]`, related: true},
		{name: "addressed only on the Create", related: true},
		{name: "mentions a local user", extra: `"tag": [{"type": "Mention", "href": "https://example.com/users/bob"}]`, related: true},
		// 公開の投稿の cc は数えない。取り込みはメンションを作らず、誰にも知らされない。
		{name: "public note only cc'ing a local user", extra: `"cc": ["https://example.com/users/bob"]`, related: false},
		{name: "home note only cc'ing a local user", extra: `"to": ["https://example.com/users/bob"], "cc": ["https://www.w3.org/ns/activitystreams#Public"]`, related: false},
		{name: "addressed to a local user that does not exist", extra: followersTo("https://example.com/users/ghost"), related: false},
		{name: "addressed to a suspended local user", extra: followersTo("https://example.com/users/sus"), related: false},
		{name: "addressed to a deleted local user", extra: followersTo("https://example.com/users/gone"), related: false},
		{name: "addressed to a remote user through a local URI", extra: followersTo("https://example.com/users/carol"), related: false},
		{name: "addressed to a local user's followers", extra: followersTo("https://example.com/users/bob/followers"), related: false},
		{name: "replies to a local note", extra: `"inReplyTo": "https://example.com/notes/n-local"`, related: true},
		// ローカルの URI の形でも、取り込んだリモートの投稿の id は「ローカルの投稿」ではない。
		{name: "replies to a remote note through a local URI", extra: `"inReplyTo": "https://example.com/notes/carol-note"`, related: false},
		{name: "replies to a followed user's note through a local URI", extra: `"inReplyTo": "https://example.com/notes/carol-note"`, setup: func(env *fullProcessorEnv) {
			env.userRepo.FollowedByLocal = map[string]bool{"carol": true}
		}, related: true},
		{name: "quotes a remote note through a local URI", extra: `"_misskey_quote": "https://example.com/notes/carol-note"`, related: false},
		{name: "replies to a local note that does not exist", extra: `"inReplyTo": "https://example.com/notes/missing"`, related: false},
		{name: "replies to a note by a followed user", extra: `"inReplyTo": "https://remote.example/notes/carol"`, setup: func(env *fullProcessorEnv) {
			env.userRepo.FollowedByLocal = map[string]bool{"carol": true}
		}, related: true},
		{name: "replies to a note by an unfollowed user", extra: `"inReplyTo": "https://remote.example/notes/carol"`, related: false},
		{name: "replies to an unknown note", extra: `"inReplyTo": "https://remote.example/notes/unknown"`, related: false},
		{name: "quotes a local note (_misskey_quote)", extra: `"_misskey_quote": "https://example.com/notes/n-local"`, related: true},
		{name: "quotes a local note (quoteUrl)", extra: `"quoteUrl": "https://example.com/notes/n-local"`, related: true},
		// FEP-044f の quote / quoteUri は取り込みで引用先につながないので数えない。
		{name: "quotes a local note (quote only)", extra: `"quote": "https://example.com/notes/n-local"`, related: false},
		{name: "quotes a local note (quoteUri only)", extra: `"quoteUri": "https://example.com/notes/n-local"`, related: false},
		{name: "quotes a remote note", extra: `"_misskey_quote": "https://remote.example/notes/carol"`, related: false},
		{name: "follow lookup fails", setup: func(env *fullProcessorEnv) {
			env.userRepo.FollowedByLocalErr = errors.New("db down")
		}, related: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newUnrelatedEnv(t)
			if tc.setup != nil {
				tc.setup(env)
			}
			body := createWith(tc.extra)
			if tc.name == "addressed only on the Create" {
				// 宛先を Create にだけ載せる実装もある。object の to/cc と合わせて見る。
				body = []byte(`{
					"type": "Create",
					"actor": "https://remote.example/users/alice",
					"to": ["https://example.com/users/bob"],
					"object": {
						"id": "` + unrelatedNoteURI + `",
						"type": "Note",
						"attributedTo": "https://remote.example/users/alice",
						"content": "hi",
						"to": ["https://remote.example/users/alice/followers"]
					}
				}`)
			}
			err := env.processor.Process(body)
			if tc.related {
				require.NoError(t, err)
				assert.True(t, stored(env), "関係のある投稿を取り込まなかった")
				return
			}
			require.ErrorIs(t, err, federation.ErrUnrelatedActivity)
			assert.False(t, stored(env), "関係の無い投稿を取り込んだ")
		})
	}
}

// 設定を切ると、本家と同じく関係の無い投稿も取り込む。
func TestProcess_CreateKeepsUnrelatedNotesWhenDisabled(t *testing.T) {
	env := newUnrelatedEnv(t)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(false), nil)
	require.NoError(t, env.processor.Process(createWith("")))
	assert.True(t, stored(env))
}

// 購読しているリレーが転送した投稿は、フォロー関係が無くても受け取る。
func TestProcessWithSigner_RelayCreateIsRelated(t *testing.T) {
	relayURI := "https://relay.example/actor"
	p, _, _, _ := relayProcessor(t, map[string]string{
		"https://remote.example/users/alice": ephActorDoc,
	}, relayURI)
	p.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	relayHost := "relay.example"
	relay := &model.User{ID: "relay", Host: &relayHost, URI: &relayURI}
	assert.NoError(t, p.ProcessWithSigner([]byte(relayCreateBody), relay))
}

// LD 署名で転送された投稿は、転送した人 (署名者) がフォローされていれば受け取る。
// Mastodon は、ローカルの利用者への返信をその利用者のフォロワーへ転送する。
func TestProcessWithSigner_CreateForwardedByFollowed(t *testing.T) {
	host := "remote.example"
	daveURI := "https://remote.example/users/dave"
	for _, tc := range []struct {
		name     string
		followed bool
	}{{"forwarder followed", true}, {"forwarder not followed", false}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newUnrelatedEnv(t)
			dave := &model.User{ID: "dave", Username: "dave", UsernameLower: "dave", Host: &host, URI: &daveURI}
			env.userRepo.Users["dave"] = dave
			if tc.followed {
				env.userRepo.FollowedByLocal = map[string]bool{"dave": true}
			}
			err := env.processor.ProcessWithSigner(createWith(""), dave)
			if tc.followed {
				require.NoError(t, err)
				assert.True(t, stored(env))
				return
			}
			require.ErrorIs(t, err, federation.ErrUnrelatedActivity)
		})
	}
}

// 関係の無いリノートは、対象を取りに行く前に捨てる。リノートした人がフォローされて
// いるか、対象がローカルの投稿なら受け取る。
func TestProcess_AnnounceDropsUnrelated(t *testing.T) {
	t.Run("no relation", func(t *testing.T) {
		env, targetURI, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
		err := env.processor.Process(announceBody("https://remote.example/announces/1", targetURI))
		require.ErrorIs(t, err, federation.ErrUnrelatedActivity)
		_, ferr := env.noteRepo.FindByURI(targetURI)
		assert.Error(t, ferr, "関係の無いリノートの対象を取り込んだ")
	})
	t.Run("announcer followed by a local user", func(t *testing.T) {
		env, targetURI, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
		host := "remote.example"
		uri := "https://remote.example/users/alice"
		env.userRepo.Users["alice"] = &model.User{ID: "alice", Username: "alice", UsernameLower: "alice", Host: &host, URI: &uri}
		env.userRepo.FollowedByLocal = map[string]bool{"alice": true}
		require.NoError(t, env.processor.Process(announceBody("https://remote.example/announces/1", targetURI)))
		_, ferr := env.noteRepo.FindByURI(targetURI)
		assert.NoError(t, ferr)
	})
	t.Run("renotes a local note", func(t *testing.T) {
		env, _, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
		env.noteRepo.Notes["n-local"] = &model.Note{ID: "n-local", UserID: "bob", Visibility: model.NoteVisibilityPublic}
		err := env.processor.Process(announceBody("https://remote.example/announces/1", "https://example.com/notes/n-local"))
		require.NoError(t, err)
		renotes := 0
		for _, n := range env.noteRepo.Notes {
			if n.RenoteID != nil && *n.RenoteID == "n-local" {
				renotes++
			}
		}
		assert.Equal(t, 1, renotes, "ローカルの投稿のリノートを取り込まなかった")
	})
	// Mastodon 系のリレーは元の Announce を LD 署名のまま転送する。署名者がリレーなら
	// 購読しているリレーから届いたものとして受け取る。
	t.Run("forwarded by a subscribed relay", func(t *testing.T) {
		env, targetURI, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
		relayURI := "https://relay.example/actor"
		env.processor.SetRelayActorChecker(&stubRelayChecker{relays: map[string]bool{relayURI: true}})
		relayHost := "relay.example"
		relay := &model.User{ID: "relay", Host: &relayHost, URI: &relayURI}
		require.NoError(t, env.processor.ProcessWithSigner(announceBody("https://remote.example/announces/1", targetURI), relay))
		_, ferr := env.noteRepo.FindByURI(targetURI)
		assert.NoError(t, ferr)
	})
	t.Run("forwarded by a followed actor", func(t *testing.T) {
		env, targetURI, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
		host := "remote.example"
		daveURI := "https://remote.example/users/dave"
		dave := &model.User{ID: "dave", Host: &host, URI: &daveURI}
		env.userRepo.Users["dave"] = dave
		env.userRepo.FollowedByLocal = map[string]bool{"dave": true}
		require.NoError(t, env.processor.ProcessWithSigner(announceBody("https://remote.example/announces/1", targetURI), dave))
	})
	t.Run("renotes a remote note through a local URI", func(t *testing.T) {
		env, _, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
		host := "remote.example"
		env.noteRepo.Notes["carol-note"] = &model.Note{ID: "carol-note", UserID: "carol", UserHost: &host, Visibility: model.NoteVisibilityPublic}
		err := env.processor.Process(announceBody("https://remote.example/announces/1", "https://example.com/notes/carol-note"))
		require.ErrorIs(t, err, federation.ErrUnrelatedActivity)
	})
	t.Run("disabled", func(t *testing.T) {
		env, targetURI, _ := newAnnounceTargetEnv(t)
		env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(false), nil)
		require.NoError(t, env.processor.Process(announceBody("https://remote.example/announces/1", targetURI)))
		_, ferr := env.noteRepo.FindByURI(targetURI)
		assert.NoError(t, ferr)
	})
}

// コレクションの中の関係の無い投稿は、他の項目を止めずに捨てる。
func TestProcess_CollectionSkipsUnrelatedItems(t *testing.T) {
	env := newUnrelatedEnv(t)
	body := []byte(`{
		"type": "OrderedCollection",
		"actor": "https://remote.example/users/alice",
		"orderedItems": [{
			"id": "https://remote.example/activities/c1",
			"type": "Create",
			"actor": "https://remote.example/users/alice",
			"object": {
				"id": "` + unrelatedNoteURI + `",
				"type": "Note",
				"attributedTo": "https://remote.example/users/alice",
				"content": "hi",
				"to": ["https://www.w3.org/ns/activitystreams#Public"]
			}
		}]
	}`)
	require.NoError(t, env.processor.Process(body))
	assert.False(t, stored(env))
}
