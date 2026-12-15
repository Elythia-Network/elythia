package federation_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

func likeBody(targetURI string) []byte {
	return []byte(`{
		"id": "https://remote.example/likes/1",
		"type": "Like",
		"actor": "https://remote.example/users/alice",
		"object": "` + targetURI + `",
		"content": "👍"
	}`)
}

func undoOfBody(innerType, targetURI string) []byte {
	return []byte(`{
		"id": "https://remote.example/undo/1",
		"type": "Undo",
		"actor": "https://remote.example/users/alice",
		"object": {
			"id": "https://remote.example/inner/1",
			"type": "` + innerType + `",
			"actor": "https://remote.example/users/alice",
			"object": "` + targetURI + `"
		}
	}`)
}

func noteStored(env *fullProcessorEnv, uri string) bool {
	_, err := env.noteRepo.FindByURI(uri)
	return err == nil
}

// 設定が有効なら、いいねと取り消しの対象の知らない投稿を取りに行かない (#4436)。
// 本家の like / undoLike も DB だけを引く。Misskey はリアクションをリアクションした
// 人のフォロワーにも配るので、取りに行くと他のサーバーの投稿を次々に取り込む。
func TestProcess_LikeAndUndoDoNotFetchUnknownNotes(t *testing.T) {
	for _, tc := range []struct {
		name string
		body func(targetURI string) []byte
	}{
		{"Like", likeBody},
		{"Undo(Like)", func(u string) []byte { return undoOfBody("Like", u) }},
		{"Undo(Announce)", func(u string) []byte { return undoOfBody("Announce", u) }},
	} {
		t.Run(tc.name+" enabled", func(t *testing.T) {
			env, targetURI, _ := newAnnounceTargetEnv(t)
			env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
			require.NoError(t, env.processor.Process(tc.body(targetURI)))
			assert.False(t, noteStored(env, targetURI), "知らない投稿を取り込んだ")
			assert.Empty(t, env.reactionRepo.Reactions)
		})
		t.Run(tc.name+" disabled", func(t *testing.T) {
			env, targetURI, _ := newAnnounceTargetEnv(t)
			env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(false), nil)
			require.NoError(t, env.processor.Process(tc.body(targetURI)))
			assert.True(t, noteStored(env, targetURI), "設定が無効なら今までどおり取り込む")
		})
	}
}

// 設定が有効でも、知っている投稿へのいいねと取り消しは今までどおり扱う。
func TestProcess_LikeAndUndoOnStoredNotes(t *testing.T) {
	env, targetURI, _ := newAnnounceTargetEnv(t)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	host := "remote.example"
	uri := targetURI
	env.noteRepo.Notes["boosted"] = &model.Note{ID: "boosted", UserID: "bob", UserHost: &host, URI: &uri, Visibility: model.NoteVisibilityPublic}
	env.noteRepo.Notes["n-local"] = &model.Note{ID: "n-local", UserID: "bob", Visibility: model.NoteVisibilityPublic}

	require.NoError(t, env.processor.Process(likeBody(targetURI)))
	require.Len(t, env.reactionRepo.Reactions, 1, "知っているリモートの投稿へのいいね")
	require.NoError(t, env.processor.Process(undoOfBody("Like", targetURI)))
	assert.Empty(t, env.reactionRepo.Reactions, "知っているリモートの投稿へのいいねの取り消し")

	// ローカルの投稿は `{url}/notes/<id>` で引く。
	require.NoError(t, env.processor.Process(likeBody("https://example.com/notes/n-local")))
	require.Len(t, env.reactionRepo.Reactions, 1, "ローカルの投稿へのいいね")
	for _, r := range env.reactionRepo.Reactions {
		assert.Equal(t, "n-local", r.NoteID)
	}
	require.NoError(t, env.processor.Process(likeBody("https://example.com/notes/missing")))
	assert.Len(t, env.reactionRepo.Reactions, 1, "無いローカルの投稿へのいいねは捨てる")
}

// 対象を DB から引けないときは、捨てずに失敗を返す (送り直しで拾う)。
func TestProcess_LikeLookupFailureIsRetried(t *testing.T) {
	env, targetURI, _ := newAnnounceTargetEnv(t)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	env.noteRepo.FindByURIErr = errors.New("db down")
	err := env.processor.Process(likeBody(targetURI))
	require.Error(t, err)
	assert.NotErrorIs(t, err, federation.ErrUnrelatedActivity)
}

const (
	addActorURI    = "https://remote.example/users/alice"
	addFeaturedURI = "https://remote.example/users/alice/collections/featured"
	addNoteURI     = "https://remote.example/notes/pinned"
)

// newAddEnv returns a processor taking alice's Add, with alice stored (her
// featured collection declared) and her note addNoteURI fetchable but not
// stored.
func newAddEnv(t *testing.T) (*fullProcessorEnv, *testutil.MockUserNotePiningRepository) {
	t.Helper()
	env := newFullProcessorDocs(t, map[string]string{
		addActorURI: featuredActor("remote.example", "alice", addFeaturedURI),
		addNoteURI:  featuredNote(addNoteURI, addActorURI, "pinned"),
	})
	pins := testutil.NewMockUserNotePiningRepository()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	env.processor.SetPinningRepo(pins, idGen)
	host := "remote.example"
	actorURI, featured := addActorURI, addFeaturedURI
	env.userRepo.Users["alice"] = &model.User{ID: "alice", Username: "alice", UsernameLower: "alice", Host: &host,
		URI: &actorURI, Featured: &featured}
	return env, pins
}

func addBody() []byte {
	return []byte(`{
		"type": "Add",
		"actor": "` + addActorURI + `",
		"object": "` + addNoteURI + `",
		"target": "` + addFeaturedURI + `"
	}`)
}

// 知らない投稿のピン留めは、ローカルの誰かがフォローしている人のときだけ取りに行く
// (#4436)。設定が無効なら今までどおり取りに行く。
func TestProcess_AddFetchesUnknownNotesOnlyWhenRelated(t *testing.T) {
	for _, tc := range []struct {
		name    string
		policy  bool
		setup   func(env *fullProcessorEnv)
		fetched bool
	}{
		{name: "no relation", policy: true, fetched: false},
		{name: "followed by a local user", policy: true, setup: func(env *fullProcessorEnv) {
			env.userRepo.FollowedByLocal = map[string]bool{"alice": true}
		}, fetched: true},
		{name: "follow lookup fails", policy: true, setup: func(env *fullProcessorEnv) {
			env.userRepo.FollowedByLocalErr = errors.New("db down")
		}, fetched: true},
		{name: "disabled", policy: false, fetched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, pins := newAddEnv(t)
			env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(tc.policy), nil)
			if tc.setup != nil {
				tc.setup(env)
			}
			err := env.processor.Process(addBody())
			if !tc.fetched {
				require.ErrorIs(t, err, federation.ErrUnrelatedActivity)
				assert.False(t, noteStored(env, addNoteURI), "関係の無い人のピン留めの投稿を取り込んだ")
				assert.Empty(t, pins.Pinings)
				return
			}
			require.NoError(t, err)
			assert.True(t, noteStored(env, addNoteURI))
			assert.Len(t, pins.Pinings, 1)
		})
	}
}

// 知っている投稿のピン留めは、フォローされていなくても今までどおり受ける。
func TestProcess_AddStoredNoteWithoutRelation(t *testing.T) {
	env, pins := newAddEnv(t)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	host := "remote.example"
	uri := addNoteURI
	env.noteRepo.Notes["pinned"] = &model.Note{ID: "pinned", UserID: "alice", UserHost: &host, URI: &uri, Visibility: model.NoteVisibilityPublic}
	require.NoError(t, env.processor.Process(addBody()))
	assert.Len(t, pins.Pinings, 1)
}

// 設定が有効なら、ローカルの誰もフォローしていない actor を解決しても、ピン留めの
// 一覧を取りに行かない (#4436)。フォローされている人は今までどおり取り込む。
func TestUpdateFeatured_SkipsUnrelatedActors(t *testing.T) {
	const (
		actorURI = "https://remote.example/users/alice"
		featured = "https://remote.example/users/alice/collections/featured"
		note1    = "https://remote.example/notes/1"
	)
	docs := map[string]string{
		actorURI: featuredActor("remote.example", "alice", featured),
		featured: featuredCollection(featured, "OrderedCollection", note1),
		note1:    featuredNote(note1, actorURI, "first"),
	}
	for _, tc := range []struct {
		name     string
		policy   federation.UnrelatedNotePolicy
		followed bool
		err      error
		fetched  bool
	}{
		{name: "no relation", policy: unrelatedPolicy(true), fetched: false},
		{name: "followed by a local user", policy: unrelatedPolicy(true), followed: true, fetched: true},
		{name: "follow lookup fails", policy: unrelatedPolicy(true), err: errors.New("db down"), fetched: true},
		{name: "disabled", policy: unrelatedPolicy(false), fetched: true},
		{name: "not wired", policy: nil, fetched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newFeaturedEnv(t, docs)
			env.resolver.SetUnrelatedNotePolicy(tc.policy)
			env.users.FollowedByLocalErr = tc.err
			// 解決の前は行が無いので、作られる行の id ではなく全員をフォローされている扱いにする。
			if tc.followed {
				env.users.FollowedByLocalAll = true
			}
			user, err := env.resolver.ResolveActor(actorURI)
			require.NoError(t, err)
			assert.Equal(t, tc.fetched, env.fetcher.fetched(featured))
			if tc.fetched {
				assert.Equal(t, []string{note1}, env.pinnedNoteURIs(t, user.ID))
			} else {
				assert.Empty(t, env.pinnedNoteURIs(t, user.ID))
			}
		})
	}
}

// 取り消しの object が別名 URL で DB から引けないとき、送ってきた人がフォローされて
// いれば以前どおり取りに行き、正規の行のリノートを消す。フォローされていなければ
// 取りに行かない (その人のリノートは作られていない)。
func TestProcess_UndoAnnounceThroughAliasURI(t *testing.T) {
	for _, followed := range []bool{true, false} {
		t.Run(map[bool]string{true: "followed", false: "not followed"}[followed], func(t *testing.T) {
			env, targetURI, aliasURI := newAnnounceTargetEnv(t)
			env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(false), nil)
			require.NoError(t, env.processor.Process(announceBody("https://remote.example/announces/1", targetURI)))
			renotes := func() int {
				n := 0
				for _, note := range env.noteRepo.Notes {
					if note.RenoteID != nil {
						n++
					}
				}
				return n
			}
			require.Equal(t, 1, renotes())

			env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
			for _, u := range env.userRepo.Users {
				if u.Username == "alice" {
					env.userRepo.FollowedByLocal = map[string]bool{u.ID: followed}
				}
			}
			require.NoError(t, env.processor.Process(undoOfBody("Announce", aliasURI)))
			if followed {
				assert.Zero(t, renotes(), "別名 URL の取り消しでリノートが消えない")
				return
			}
			assert.Equal(t, 1, renotes())
		})
	}
}

// ローカルの投稿を指す Add は、関係の無い投稿として記録しない (本人の投稿でないので
// 今までどおり黙って捨てる)。
func TestProcess_AddOfLocalNoteIsNotUnrelated(t *testing.T) {
	env, pins := newAddEnv(t)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	env.noteRepo.Notes["n-local"] = &model.Note{ID: "n-local", UserID: "bob", Visibility: model.NoteVisibilityPublic}
	body := []byte(`{
		"type": "Add",
		"actor": "` + addActorURI + `",
		"object": "https://example.com/notes/n-local",
		"target": "` + addFeaturedURI + `"
	}`)
	require.NoError(t, env.processor.Process(body))
	assert.Empty(t, pins.Pinings)
}

// フォローされている人の Undo(Like) も、知らない投稿を取りに行かない。Misskey は
// リアクションの取り消しもフォロワーに配るので、取りに行くと他のサーバーの投稿を取り込む。
func TestProcess_UndoLikeByFollowedActorDoesNotFetch(t *testing.T) {
	env, targetURI, _ := newAnnounceTargetEnv(t)
	env.processor.SetUnrelatedNotePolicy(unrelatedPolicy(true), nil)
	env.userRepo.FollowedByLocalAll = true
	require.NoError(t, env.processor.Process(undoOfBody("Like", targetURI)))
	assert.False(t, noteStored(env, targetURI), "フォローされている人の Undo(Like) で知らない投稿を取り込んだ")
}
