package stream

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
)

// hookInstances counts the lookups per host and runs onHost inside them. It
// stands for the DB queries of a pack.
type hookInstances struct {
	mu     sync.Mutex
	calls  map[string]int
	onHost func(host string, call int)
}

func (h *hookInstances) FindManyByHosts(hosts []string) ([]*model.Instance, error) {
	for _, host := range hosts {
		h.mu.Lock()
		if h.calls == nil {
			h.calls = map[string]int{}
		}
		h.calls[host]++
		n := h.calls[host]
		h.mu.Unlock()
		if h.onHost != nil {
			h.onHost(host, n)
		}
	}
	return nil, nil
}

func (h *hookInstances) count(host string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[host]
}

type packedNoteFixture struct {
	np        *NotePublisher
	pub       *stubPublisher
	instances *hookInstances
	idGen     id.Generator
}

func newPackedNoteFixture() *packedNoteFixture {
	f := &packedNoteFixture{pub: &stubPublisher{}, instances: &hookInstances{}}
	f.idGen, _ = id.NewGenerator("aidx")
	f.np = NewNotePublisher(f.pub, f.idGen, nil)
	f.np.SetInstanceLookup(f.instances)
	return f
}

// note returns a note whose author is on host, so a pack of it is one lookup
// of host.
func (f *packedNoteFixture) note(host string) (*model.Note, *model.User) {
	u := &model.User{ID: "u-" + host, Username: "before", Host: &host}
	return &model.Note{ID: f.idGen.Generate(time.Now()), UserID: u.ID, UserHost: &host, Visibility: model.NoteVisibilityPublic}, u
}

func waitFor(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

// Notes fanned out at the same time do not evict each other.
func TestNotePublisher_InterleavedNotesArePackedOnce(t *testing.T) {
	f := newPackedNoteFixture()
	a, ua := f.note("a.example")
	b, ub := f.note("b.example")
	for i := range 5 {
		f.np.PublishNote(fmt.Sprintf("homeTimeline:%d", i), a, ua)
		f.np.PublishNoteMany([]string{fmt.Sprintf("homeTimeline:%d", i)}, b, ub)
	}
	assert.Equal(t, 1, f.instances.count("a.example"))
	assert.Equal(t, 1, f.instances.count("b.example"))
	assert.Len(t, f.pub.payloads, 10)
}

// The pack of one note does not hold up another note, and callers of the same
// note wait for the pack in flight instead of packing it again.
func TestNotePublisher_PackDoesNotBlockOtherNotes(t *testing.T) {
	f := newPackedNoteFixture()
	started, release := make(chan struct{}), make(chan struct{})
	f.instances.onHost = func(host string, call int) {
		if host == "slow.example" && call == 1 {
			close(started)
			<-release
		}
	}
	slow, us := f.note("slow.example")
	fast, uf := f.note("fast.example")
	var wg sync.WaitGroup
	wg.Go(func() { f.np.PublishNote("homeTimeline:first", slow, us) })
	waitFor(t, started, "the slow note was not packed")

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.np.PublishNote("homeTimeline:fast", fast, uf)
	}()
	waitFor(t, done, "a note waited for the pack of another note")

	var entered atomic.Int32
	for i := range 4 {
		wg.Go(func() {
			entered.Add(1)
			f.np.PublishNote(fmt.Sprintf("homeTimeline:%d", i), slow, us)
		})
	}
	require.Eventually(t, func() bool { return entered.Load() == 4 }, 10*time.Second, time.Millisecond)
	// 相乗りする側が flight で待ち始めるまでの余裕。早すぎても、覚えた本文を使うだけで落ちない。
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	assert.Equal(t, 1, f.instances.count("slow.example"))
	assert.Len(t, f.pub.payloads, 6)
}

// A pack that started before DropLocal is neither kept nor joined by a call
// made after it (#3736).
func TestNotePublisher_DropLocalDuringPack(t *testing.T) {
	f := newPackedNoteFixture()
	started, release := make(chan struct{}), make(chan struct{})
	f.instances.onHost = func(_ string, call int) {
		if call == 1 {
			close(started)
			<-release
		}
	}
	n, u := f.note("a.example")
	var wg sync.WaitGroup
	wg.Go(func() { f.np.PublishNote("homeTimeline:old", n, u) })
	waitFor(t, started, "the note was not packed")

	f.np.DropLocal()
	after := *u
	after.Username = "after"
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.np.PublishNote("homeTimeline:new", n, &after)
	}()
	waitFor(t, done, "a call after DropLocal joined the pack that started before it")
	close(release)
	wg.Wait()

	f.np.PublishNote("homeTimeline:later", n, u)
	assert.Equal(t, 2, f.instances.count("a.example"))
	names := map[string]string{}
	for i, topic := range f.pub.topics {
		var body struct {
			User struct {
				Username string `json:"username"`
			} `json:"user"`
		}
		require.NoError(t, json.Unmarshal(f.pub.payloads[i].(json.RawMessage), &body))
		names[topic] = body.User.Username
	}
	assert.Equal(t, map[string]string{"homeTimeline:old": "before", "homeTimeline:new": "after", "homeTimeline:later": "after"}, names)
}

// A packed note is reused for packedNoteTTL only, and only so many are kept.
func TestNotePublisher_PackedNotesExpireAndAreBounded(t *testing.T) {
	f := newPackedNoteFixture()
	now := time.Now()
	f.np.packed.now = func() time.Time { return now }
	n, u := f.note("a.example")
	f.np.PublishNote("homeTimeline:1", n, u)
	now = now.Add(packedNoteTTL - time.Millisecond)
	f.np.PublishNote("homeTimeline:2", n, u)
	require.Equal(t, 1, f.instances.count("a.example"))
	now = now.Add(time.Millisecond)
	f.np.PublishNote("homeTimeline:3", n, u)
	assert.Equal(t, 2, f.instances.count("a.example"))

	for i := range 2 * packedNoteCacheSize {
		m, mu := f.note(fmt.Sprintf("h%d.example", i))
		f.np.PublishNote("homeTimeline:1", m, mu)
	}
	assert.Equal(t, packedNoteCacheSize, f.np.packed.lru.Len())
}

// A failed or panicking pack is not kept, and the next call packs again.
func TestPackedNoteCache_FailureIsNotKept(t *testing.T) {
	c := newPackedNoteCache()
	assert.Nil(t, c.get("n1", func() []byte { return nil }))
	assert.Panics(t, func() { c.get("n1", func() []byte { panic("boom") }) })
	assert.Equal(t, []byte("ok"), c.get("n1", func() []byte { return []byte("ok") }))
}

// 編集した後に同じノートをもう一度配っても、編集前に組み立てた本文を流さない (#4590)。
func TestNotePublisher_EditedNoteIsPackedAgain(t *testing.T) {
	f := newPackedNoteFixture()
	n, u := f.note("a.example")
	before, after := "before edit", "after edit"
	n.Text = &before
	f.np.PublishNote("homeTimeline:1", n, u)

	edited := *n
	at := time.Now()
	edited.Text, edited.UpdatedAt = &after, &at
	f.np.PublishNote("homeTimeline:1", &edited, u)
	f.np.PublishNote("homeTimeline:2", &edited, u)
	assert.Equal(t, 2, f.instances.count("a.example"), "同じ版は使い回す")
	require.Len(t, f.pub.payloads, 3)
	for i, want := range []string{before, after, after} {
		body, err := json.Marshal(f.pub.payloads[i])
		require.NoError(t, err)
		assert.Contains(t, string(body), want)
	}
}
