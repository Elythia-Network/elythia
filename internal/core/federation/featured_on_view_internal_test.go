package federation

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/bgwork"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type viewPolicy bool

func (p viewPolicy) RejectUnrelatedNotes() bool { return bool(p) }

// countingFixtureFetcher serves canned documents and counts the requests per URI.
type countingFixtureFetcher struct {
	docs  map[string]string
	mu    sync.Mutex
	calls map[string]int
}

func (f *countingFixtureFetcher) count(uri string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[uri]
}

func (f *countingFixtureFetcher) FetchObject(uri string) ([]byte, error) {
	f.mu.Lock()
	f.calls[uri]++
	f.mu.Unlock()
	if body, ok := f.docs[uri]; ok {
		return []byte(body), nil
	}
	return nil, errors.New("no fixture for " + uri)
}

const (
	viewActorURI    = "https://remote.example/users/alice"
	viewFeaturedURI = "https://remote.example/users/alice/collections/featured"
	viewNoteURI     = "https://remote.example/notes/v1"
)

type featuredOnViewEnv struct {
	view    *FeaturedOnView
	users   *testutil.MockUserRepository
	pins    *testutil.MockUserNotePiningRepository
	fetcher *countingFixtureFetcher
	mr      *miniredis.Miniredis
	alice   *model.User
}

// newFeaturedOnViewEnv returns a FeaturedOnView running the fetch inline, with
// alice stored (her featured collection listing viewNoteURI) and the setting
// that keeps unrelated notes out turned on.
func newFeaturedOnViewEnv(t *testing.T) *featuredOnViewEnv {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	users := testutil.NewMockUserRepository()
	notes := testutil.NewMockNoteRepository()
	pins := testutil.NewMockUserNotePiningRepository()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	fetcher := &countingFixtureFetcher{calls: map[string]int{}, docs: map[string]string{
		viewActorURI: `{"@context": "https://www.w3.org/ns/activitystreams", "id": "` + viewActorURI + `", "type": "Person",
			"preferredUsername": "alice", "inbox": "` + viewActorURI + `/inbox", "publicKey": {"publicKeyPem": "PEM"}}`,
		viewFeaturedURI: `{"@context": "https://www.w3.org/ns/activitystreams", "id": "` + viewFeaturedURI + `",
			"type": "OrderedCollection", "orderedItems": ["` + viewNoteURI + `"]}`,
		viewNoteURI: `{"@context": "https://www.w3.org/ns/activitystreams", "id": "` + viewNoteURI + `", "type": "Note",
			"attributedTo": "` + viewActorURI + `", "content": "pinned", "to": ["https://www.w3.org/ns/activitystreams#Public"]}`,
	}}
	r := NewResolverNilDeps(users, notes, activitypub.NewURLBuilder("https://example.com"), fetcher, idGen)
	r.SetPinningRepo(pins, idGen)
	r.SetUnrelatedNotePolicy(viewPolicy(true))

	host := "remote.example"
	actorURI, featured := viewActorURI, viewFeaturedURI
	alice := &model.User{ID: "alice", Username: "alice", UsernameLower: "alice", Host: &host, URI: &actorURI, Featured: &featured}
	users.Users["alice"] = alice

	view := NewFeaturedOnView(r, rdb)
	view.run = func(f func()) { f() }
	return &featuredOnViewEnv{view: view, users: users, pins: pins, fetcher: fetcher, mr: mr, alice: alice}
}

// フォローされていない人のピン留めは、プロフィールを開いたときに取りに行く (#4436)。
// 同じ人は interval のあいだ取り直さない。
func TestFeaturedOnView_FetchesUnrelatedActorOncePerInterval(t *testing.T) {
	env := newFeaturedOnViewEnv(t)
	env.view.Request(env.alice)
	assert.Equal(t, 1, env.fetcher.calls[viewFeaturedURI])
	assert.Len(t, env.pins.Pinings, 1)

	env.view.Request(env.alice)
	assert.Equal(t, 1, env.fetcher.calls[viewFeaturedURI], "interval のあいだに取り直した")
	assert.Positive(t, env.mr.TTL(featuredOnViewKeyPrefix+"alice"), "間隔の鍵に期限が無い")

	env.mr.FastForward(featuredOnViewInterval)
	env.view.Request(env.alice)
	assert.Equal(t, 2, env.fetcher.calls[viewFeaturedURI], "interval の後に取り直さない")
}

// 設定が無効なら (解決の側がいつも取りに行く)、またピン留めの一覧を持たない人・ローカルの
// 人には何もしない。Redis に鍵を置けないときも取りに行かない。
func TestFeaturedOnView_Skips(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(env *featuredOnViewEnv)
	}{
		{"setting disabled", func(env *featuredOnViewEnv) { env.view.resolver.SetUnrelatedNotePolicy(viewPolicy(false)) }},
		{"not wired", func(env *featuredOnViewEnv) { env.view.resolver.SetUnrelatedNotePolicy(nil) }},
		{"no featured collection", func(env *featuredOnViewEnv) { env.alice.Featured = nil }},
		{"local user", func(env *featuredOnViewEnv) { env.alice.Host = nil }},
		{"redis down", func(env *featuredOnViewEnv) { testutil.MiniredisDown(env.mr) }},
		{"all workers busy", func(env *featuredOnViewEnv) {
			for range featuredOnViewWorkers {
				env.view.sem <- struct{}{}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newFeaturedOnViewEnv(t)
			tc.setup(env)
			env.view.Request(env.alice)
			assert.Zero(t, env.fetcher.calls[viewFeaturedURI])
			assert.Empty(t, env.pins.Pinings)
		})
	}
}

// 混んでいて取りに行かなかったときは、間隔の鍵を置かない (次に開いたときに取りに行く)。
func TestFeaturedOnView_BusyLeavesNoInterval(t *testing.T) {
	env := newFeaturedOnViewEnv(t)
	for range featuredOnViewWorkers {
		env.view.sem <- struct{}{}
	}
	env.view.Request(env.alice)
	for range featuredOnViewWorkers {
		<-env.view.sem
	}
	env.view.Request(env.alice)
	assert.Equal(t, 1, env.fetcher.calls[viewFeaturedURI])
}

// Redis か resolver が無ければ作らない。nil の Request は何もしない。
func TestNewFeaturedOnView_NilDeps(t *testing.T) {
	assert.Nil(t, NewFeaturedOnView(nil, redis.NewClient(&redis.Options{})))
	assert.Nil(t, NewFeaturedOnView(&Resolver{}, nil))
	var view *FeaturedOnView
	view.Request(&model.User{ID: "x"})
}

// フォローされている人も、開いたときに取りに行く。フォローされていないうちに取り込まれた
// 人をフォローした直後は、解決の側が actor を取り直すまでピン留めが無いため。
// フォローの照会は流さない (照会に失敗する状態でも取りに行く)。
func TestFeaturedOnView_FetchesFollowedActors(t *testing.T) {
	env := newFeaturedOnViewEnv(t)
	env.users.FollowedByLocal = map[string]bool{"alice": true}
	env.users.FollowedByLocalErr = errors.New("must not be looked up")
	env.view.Request(env.alice)
	assert.Equal(t, 1, env.fetcher.calls[viewFeaturedURI])
	assert.Len(t, env.pins.Pinings, 1)
}

// 取得はサーバーの世代の箱で動かす (#3661)。世代を止めた後は走らせない (閉じた DB へ
// 書きに行かない)。止める前は箱が取得を待つ。
func TestFeaturedOnView_RunsInTheServerGeneration(t *testing.T) {
	env := newFeaturedOnViewEnv(t)
	group := bgwork.New()
	env.view.resolver.background = group
	view := NewFeaturedOnView(env.view.resolver, env.view.rdb)
	view.Request(env.alice)
	group.Stop(context.Background())
	assert.Equal(t, 1, env.fetcher.calls[viewFeaturedURI], "世代の箱が取得を待たなかった")

	env.mr.FlushAll()
	view.Request(env.alice)
	// 箱の外で走らせる実装だと取得は非同期に起きるので、しばらく見張る。
	assert.Never(t, func() bool { return env.fetcher.count(viewFeaturedURI) > 1 }, 300*time.Millisecond, 10*time.Millisecond,
		"世代を止めた後に取得した")
}
