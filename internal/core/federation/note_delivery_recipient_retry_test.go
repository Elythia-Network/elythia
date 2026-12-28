package federation_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/core/federation"
	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notedelivery"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/queue"
	"github.com/elythia-network/elythia/internal/queue/driver"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/elythia-network/elythia/plugin"
)

// readFaults fails the first reads of each kind: failures is how many, by the
// name of the read, and reads counts them.
type readFaults struct {
	failures map[string]int
	err      error
	reads    map[string]int
	onFail   func()
}

func (f *readFaults) read(name string) error {
	f.reads[name]++
	if f.reads[name] > f.failures[name] {
		return nil
	}
	if f.onFail != nil {
		f.onFail()
	}
	return f.err
}

type faultyUsers struct {
	*testutil.MockUserRepository
	faults *readFaults
}

func (r faultyUsers) FindByID(id string) (*model.User, error) {
	if err := r.faults.read("user " + id); err != nil {
		return nil, err
	}
	return r.MockUserRepository.FindByID(id)
}

func (r faultyUsers) FindManyByIDs(ids []string) ([]*model.User, error) {
	if err := r.faults.read("mentions"); err != nil {
		return nil, err
	}
	return r.MockUserRepository.FindManyByIDs(ids)
}

type faultyFollowings struct {
	*testutil.MockFollowingRepository
	faults *readFaults
}

func (r faultyFollowings) ListRemoteFollowerInboxes(userID string) ([]model.RemoteInbox, error) {
	if err := r.faults.read("followers"); err != nil {
		return nil, err
	}
	return r.MockFollowingRepository.ListRemoteFollowerInboxes(userID)
}

type faultyKeypairs struct {
	*testutil.MockUserKeypairRepository
	faults *readFaults
}

func (r faultyKeypairs) FindByUserID(userID string) (*model.UserKeypair, error) {
	if err := r.faults.read("key"); err != nil {
		return nil, err
	}
	return r.MockUserKeypairRepository.FindByUserID(userID)
}

type faultyNotes struct {
	*testutil.MockNoteRepository
	faults *readFaults
}

func (r faultyNotes) FindByID(id string) (*model.Note, error) {
	if err := r.faults.read("note " + id); err != nil {
		return nil, err
	}
	return r.MockNoteRepository.FindByID(id)
}

func (r faultyNotes) ExistingNoteIDsOnPrimary(ids []string) ([]string, error) {
	if err := r.faults.read("exists"); err != nil {
		return nil, err
	}
	return r.MockNoteRepository.ExistingNoteIDsOnPrimary(ids)
}

// faultyRelay delivers through the real DeliverService, as the relay service
// does.
type faultyRelay struct {
	deliver *federation.DeliverService
	faults  *readFaults
}

const relayInbox = "https://relay.example/inbox"

func (r faultyRelay) DeliverToAccepted(_ context.Context, signer string, _ any) error {
	if err := r.faults.read("relays"); err != nil {
		return err
	}
	return r.deliver.DeliverActivity(signer, []byte(`{}`), []string{relayInbox})
}

type retryEnv struct {
	hook      *federation.NoteDeliveryHook
	enq       *stubEnqueuer
	faults    *readFaults
	notes     *testutil.MockNoteRepository
	author    *model.User
	quote, dm *model.Note
	deliver   *federation.DeliverService
	renderer  *activitypub.Renderer
}

const followerInbox = "https://fan.example/inbox"

// newRetryEnv returns a hook that federates two notes of alice: a public quote
// of quoted's note that replies to replied's and mentions mentioned and fan
// (whose inbox the followers' delivery covers), and a note to vis1 and vis2.
func newRetryEnv(t *testing.T, failures map[string]int, enqueuer queue.Enqueuer) *retryEnv {
	t.Helper()
	// 条件を付けないプラグインを入れて、投稿がまだあるかの確認も通す。
	return newRetryEnvWithRules(t, failures, enqueuer, (&ruleSource{}).registry(t))
}

func newRetryEnvWithRules(t *testing.T, failures map[string]int, enqueuer queue.Enqueuer, rules *notedelivery.Registry) *retryEnv {
	t.Helper()
	if failures == nil {
		failures = map[string]int{}
	}
	e := &retryEnv{enq: &stubEnqueuer{}, faults: &readFaults{failures: failures, err: errors.New("db down"), reads: map[string]int{}}}
	if enqueuer == nil {
		enqueuer = e.enq
	}
	users, followings := testutil.NewMockUserRepository(), testutil.NewMockFollowingRepository()
	keypairs := testutil.NewMockUserKeypairRepository()
	e.notes = testutil.NewMockNoteRepository()
	e.author = makeLocalAuthor(t, users, keypairs)
	followings.RemoteInboxes[e.author.ID] = []string{followerInbox}
	for _, name := range []string{"mentioned", "replied", "quoted", "vis1", "vis2"} {
		remoteUser(users, name, name+".example")
	}
	fan := remoteUser(users, "fan", "fan.example")
	shared := followerInbox
	fan.SharedInbox = &shared
	for _, name := range []string{"replied", "quoted"} {
		host := name + ".example"
		e.notes.Notes[name+"-note"] = &model.Note{ID: name + "-note", UserID: name, UserHost: &host, Visibility: model.NoteVisibilityPublic}
	}
	text, reply, renote := "hello", "replied-note", "quoted-note"
	e.quote = makeNote(e.author.ID, model.NoteVisibilityPublic)
	e.quote.Text, e.quote.ReplyID, e.quote.RenoteID = &text, &reply, &renote
	e.quote.Mentions = model.StringArray{"mentioned", "fan"}
	e.dm = makeNote(e.author.ID, model.NoteVisibilitySpecified)
	e.dm.ID += "d"
	e.dm.Text, e.dm.VisibleUserIDs = &text, model.StringArray{"vis1", "vis2"}
	e.notes.Notes[e.quote.ID], e.notes.Notes[e.dm.ID] = e.quote, e.dm

	urls := activitypub.NewURLBuilder("https://example.com")
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	fUsers := faultyUsers{users, e.faults}
	deliver := federation.NewDeliverService(enqueuer, fUsers, faultyFollowings{followings, e.faults}, faultyKeypairs{keypairs, e.faults}, urls, nil)
	e.deliver, e.renderer = deliver, activitypub.NewRenderer(urls)
	e.hook = federation.NewNoteDeliveryHook(deliver, e.renderer, urls, idGen, fUsers,
		faultyNotes{e.notes, e.faults}, rules)
	e.hook.SetRelayBroadcaster(faultyRelay{deliver, e.faults})
	e.hook.SetRenderRetryDelays(time.Millisecond, time.Millisecond)
	return e
}

func userInbox(name string) string { return "https://" + name + ".example/users/" + name + "/inbox" }

func quoteInboxes() []string {
	return []string{followerInbox, relayInbox, userInbox("mentioned"), userInbox("replied"), userInbox("quoted")}
}

func dmInboxes() []string { return []string{userInbox("vis1"), userInbox("vis2")} }

var noteDeliveries = map[string]func(*testing.T, *retryEnv, *model.Note){
	"create": func(_ *testing.T, e *retryEnv, n *model.Note) { e.hook.OnNoteCreated(n, e.author) },
	"edit": func(_ *testing.T, e *retryEnv, n *model.Note) {
		// 編集で外した相手にも届く。
		n.Mentions = model.StringArray{}
		e.hook.OnNoteEdited(n, e.author, corenote.EditedFrom{Visibility: n.Visibility, Mentions: model.StringArray{"mentioned", "fan"}})
	},
}

// #4637: whichever read of the recipients fails first, everyone gets the note
// exactly once.
func TestNoteDeliveryHook_RetriesRecipientReads(t *testing.T) {
	for kind, deliver := range noteDeliveries {
		for _, read := range []string{"followers", "user alice", "key", "mentions", "note replied-note", "user replied",
			"note quoted-note", "user quoted", "relays", "exists"} {
			for _, failures := range []int{1, 2} {
				t.Run(kind+"/"+read, func(t *testing.T) {
					e := newRetryEnv(t, map[string]int{read: failures}, nil)
					deliver(t, e, e.quote)
					assert.Greater(t, e.faults.reads[read], failures, "the read was not reached again")
					assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
				})
			}
		}
	}
	for _, read := range []string{"user vis1", "user vis2", "user alice", "key"} {
		t.Run("specified/"+read, func(t *testing.T) {
			e := newRetryEnv(t, map[string]int{read: 1}, nil)
			e.hook.OnNoteCreated(e.dm, e.author)
			assert.ElementsMatch(t, dmInboxes(), enqueuedInboxes(e.enq))
		})
	}
}

// Every read once and nothing twice while the database works.
func TestNoteDeliveryHook_ReadsRecipientsOnce(t *testing.T) {
	for kind, deliver := range noteDeliveries {
		t.Run(kind, func(t *testing.T) {
			e := newRetryEnv(t, nil, nil)
			deliver(t, e, e.quote)
			assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
			for _, read := range []string{"followers", "mentions", "note replied-note", "user replied", "relays", "exists"} {
				assert.Equal(t, 1, e.faults.reads[read], read)
			}
		})
	}
}

// A read that keeps failing costs only the recipients it was for.
func TestNoteDeliveryHook_KeepsFailingRecipientRead(t *testing.T) {
	without := func(gone string) []string {
		return slices.DeleteFunc(quoteInboxes(), func(inbox string) bool { return inbox == gone })
	}
	for read, want := range map[string][]string{
		// フォロワーの一覧を最後まで読めなければ、直接の相手は fan も含めて個別に配る。
		"followers":    append(without(followerInbox), userInbox("fan")),
		"user replied": without(userInbox("replied")),
		"relays":       without(relayInbox),
		"exists":       nil,
		"key":          nil,
	} {
		t.Run(read, func(t *testing.T) {
			e := newRetryEnv(t, map[string]int{read: 100}, nil)
			e.hook.OnNoteCreated(e.quote, e.author)
			assert.ElementsMatch(t, want, enqueuedInboxes(e.enq))
			if read != "key" {
				assert.Equal(t, 3, e.faults.reads[read])
			}
		})
	}
}

// A missing row is not read again.
func TestNoteDeliveryHook_DoesNotRetryMissingRecipients(t *testing.T) {
	for _, read := range []string{"note replied-note", "user replied"} {
		t.Run(read, func(t *testing.T) {
			e := newRetryEnv(t, map[string]int{read: 100}, nil)
			e.faults.err = repository.ErrNotFound
			e.hook.OnNoteCreated(e.quote, e.author)
			assert.Equal(t, 1, e.faults.reads[read])
			assert.Len(t, enqueuedInboxes(e.enq), len(quoteInboxes())-1)
		})
	}
	t.Run("specified", func(t *testing.T) {
		e := newRetryEnv(t, map[string]int{"user vis1": 100}, nil)
		e.faults.err = repository.ErrNotFound
		e.hook.OnNoteCreated(e.dm, e.author)
		assert.Equal(t, 1, e.faults.reads["user vis1"])
		assert.Equal(t, []string{userInbox("vis2")}, enqueuedInboxes(e.enq))
	})
}

// A note deleted while waiting reaches nobody else, and no approval is asked
// for its quote.
func TestNoteDeliveryHook_StopsWhenDeletedWhileWaitingForRecipients(t *testing.T) {
	e := newRetryEnv(t, map[string]int{"user replied": 1}, nil)
	quotes := &countingQuotes{}
	e.hook.SetQuoteOutbox(quotes)
	e.faults.onFail = func() { delete(e.notes.Notes, e.quote.ID) }
	e.hook.OnNoteCreated(e.quote, e.author)
	assert.NotContains(t, enqueuedInboxes(e.enq), userInbox("replied"))
	assert.Equal(t, 1, e.faults.reads["user replied"])
	assert.Zero(t, quotes.requests)

	e = newRetryEnv(t, map[string]int{"user replied": 100}, nil)
	quotes = &countingQuotes{}
	e.hook.SetQuoteOutbox(quotes)
	e.hook.OnNoteCreated(e.quote, e.author)
	assert.Equal(t, 1, quotes.requests, "one unreachable recipient does not stop the approval")
}

type countingQuotes struct{ requests int }

func (*countingQuotes) Prepare(*model.Note, *model.User) error { return nil }
func (q *countingQuotes) RequestApproval(*model.Note, *model.User) error {
	q.requests++
	return nil
}

// partialEnqueuer enqueues and then fails once, as a lost answer of the queue
// does.
type partialEnqueuer struct {
	*stubEnqueuer
	failed bool
}

func (p *partialEnqueuer) EnqueueDeliver(payload queue.DeliverPayload, opts ...driver.EnqueueOption) error {
	if err := p.stubEnqueuer.EnqueueDeliver(payload, opts...); err != nil {
		return err
	}
	if !p.failed {
		p.failed = true
		return errors.New("connection lost")
	}
	return nil
}

// A failed enqueue may have enqueued the delivery, so it is not tried again.
func TestNoteDeliveryHook_DoesNotRetryAFailedEnqueue(t *testing.T) {
	enq := &partialEnqueuer{stubEnqueuer: &stubEnqueuer{}}
	e := newRetryEnv(t, nil, enq)
	e.hook.OnNoteCreated(e.dm, e.author)
	assert.ElementsMatch(t, dmInboxes(), enqueuedInboxes(enq.stubEnqueuer))
	assert.Equal(t, 1, e.faults.reads["user vis1"])

	enq = &partialEnqueuer{stubEnqueuer: &stubEnqueuer{}}
	e = newRetryEnv(t, nil, enq)
	e.quote.Mentions = nil
	e.hook.OnNoteCreated(e.quote, e.author)
	assert.Equal(t, 1, e.faults.reads["followers"])
	assert.Len(t, enqueuedInboxes(enq.stubEnqueuer), 4)
}

// #4637: the caller of SendNoteUpdate tries a failed followers' delivery
// again. Once that is enqueued, only the other recipients are tried here.
func TestSendNoteUpdate_RetriesRecipientReads(t *testing.T) {
	for _, read := range []string{"exists", "followers", "user alice", "key"} {
		t.Run(read, func(t *testing.T) {
			e := newRetryEnv(t, map[string]int{read: 1}, nil)
			require.Error(t, e.hook.SendNoteUpdate(e.quote, e.author))
			assert.Empty(t, enqueuedInboxes(e.enq))
			require.NoError(t, e.hook.SendNoteUpdate(e.quote, e.author))
			assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
		})
	}
	for _, read := range []string{"mentions", "note replied-note", "user replied", "relays"} {
		t.Run(read, func(t *testing.T) {
			e := newRetryEnv(t, map[string]int{read: 1}, nil)
			require.NoError(t, e.hook.SendNoteUpdate(e.quote, e.author))
			assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
		})
	}
}

// An edit made while a delivery waits is what the remaining recipients get.
func TestNoteDeliveryHook_RendersAnEditMadeWhileWaitingForRecipients(t *testing.T) {
	sends := map[string]func(*retryEnv) error{
		"create": func(e *retryEnv) error { e.hook.OnNoteCreated(e.quote, e.author); return nil },
		"edit": func(e *retryEnv) error {
			e.hook.OnNoteEdited(e.quote, e.author, corenote.EditedFrom{Visibility: e.quote.Visibility})
			return nil
		},
		"approval": func(e *retryEnv) error { return e.hook.SendNoteUpdate(e.quote, e.author) },
	}
	for name, send := range sends {
		t.Run(name, func(t *testing.T) {
			e := newRetryEnv(t, map[string]int{"user replied": 1}, nil)
			e.faults.onFail = func() {
				after, at, text := *e.quote, time.Now(), "changed"
				after.Text, after.UpdatedAt = &text, &at
				e.notes.Notes[e.quote.ID] = &after
			}
			require.NoError(t, send(e))
			assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
			for _, c := range e.enq.calls {
				if c.Inbox == userInbox("replied") {
					assert.Contains(t, string(c.Body), "changed")
				}
			}
		})
	}
}

// #4637: an Announce waits for the followers in the same way, and still
// reaches the renoted author when they cannot be read.
func TestNoteDeliveryHook_RetriesAnnounceRecipientReads(t *testing.T) {
	for _, tt := range []struct {
		read     string
		failures int
		want     []string
	}{
		{"followers", 2, []string{followerInbox, userInbox("quoted")}},
		{"followers", 100, []string{userInbox("quoted")}},
		{"exists", 2, []string{followerInbox, userInbox("quoted")}},
		{"user alice", 1, []string{followerInbox, userInbox("quoted")}},
	} {
		e := newRetryEnv(t, map[string]int{tt.read: tt.failures}, nil)
		target := "quoted-note"
		renote := makeNote(e.author.ID, model.NoteVisibilityPublic)
		renote.RenoteID = &target
		e.notes.Notes[renote.ID] = renote
		e.hook.OnNoteCreated(renote, e.author)
		assert.ElementsMatch(t, tt.want, enqueuedInboxes(e.enq), "%s %d", tt.read, tt.failures)
	}
}

// The renoted author whose server a retried followers' delivery reaches does
// not get the Announce twice.
func TestNoteDeliveryHook_AnnounceWaitsForTheFollowers(t *testing.T) {
	e := newRetryEnv(t, map[string]int{"followers": 1}, nil)
	fan := "fan.example"
	e.notes.Notes["fan-note"] = &model.Note{ID: "fan-note", UserID: "fan", UserHost: &fan, Visibility: model.NoteVisibilityPublic}
	target := "fan-note"
	renote := makeNote(e.author.ID, model.NoteVisibilityPublic)
	renote.RenoteID = &target
	e.notes.Notes[renote.ID] = renote
	e.hook.OnNoteCreated(renote, e.author)
	assert.Equal(t, []string{followerInbox}, enqueuedInboxes(e.enq))
}

// A plugin that cannot tell where a note goes is asked again, and nobody gets
// the note until it answers.
func TestNoteDeliveryHook_RetriesAnUnavailableRule(t *testing.T) {
	for name, tt := range map[string]struct {
		failures, wantCalls int
		want                []string
	}{
		"recovers":      {2, 3, quoteInboxes()},
		"keeps failing": {100, 3, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e, calls := newRuleFailureEnv(t, tt.failures)
			e.hook.OnNoteCreated(e.quote, e.author)
			assert.Equal(t, tt.wantCalls, *calls)
			assert.ElementsMatch(t, tt.want, enqueuedInboxes(e.enq))
		})
	}
	t.Run("approval", func(t *testing.T) {
		e, _ := newRuleFailureEnv(t, 1)
		require.Error(t, e.hook.SendNoteUpdate(e.quote, e.author))
		assert.Empty(t, enqueuedInboxes(e.enq))
	})
	t.Run("approval reads the rule once", func(t *testing.T) {
		e, calls := newRuleFailureEnv(t, 0)
		require.NoError(t, e.hook.SendNoteUpdate(e.quote, e.author))
		assert.Equal(t, 1, *calls)
		assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
	})
	t.Run("approval reads the rule again after waiting", func(t *testing.T) {
		e, calls := newRuleFailureEnv(t, 0)
		e.faults.failures["user replied"] = 1
		require.NoError(t, e.hook.SendNoteUpdate(e.quote, e.author))
		assert.Equal(t, 2, *calls)
		assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
	})
}

// newRuleFailureEnv is newRetryEnv with a plugin whose first answers fail.
func newRuleFailureEnv(t *testing.T, failures int) (*retryEnv, *int) {
	t.Helper()
	calls := 0
	rules := notedelivery.New()
	require.NoError(t, rules.Add("flaky", plugin.NoteDeliveryRegistration{
		Prepare: func(context.Context, plugin.NoteDeliveryPrepareRequest) error { return nil },
		Targets: func(context.Context, []string) (map[string]plugin.DeliveryTargets, error) {
			if calls++; calls <= failures {
				return nil, errors.New("db down")
			}
			return nil, nil
		},
	}))
	return newRetryEnvWithRules(t, nil, nil, rules), &calls
}

// What the server decided, or cannot do, is not a failed read.
func TestNoteDeliveryHook_DoesNotRetryARefusal(t *testing.T) {
	t.Run("no key", func(t *testing.T) {
		e := newRetryEnv(t, nil, nil)
		e.faults.failures["key"], e.faults.err = 100, repository.ErrNotFound
		e.hook.OnNoteCreated(e.quote, e.author)
		assert.Empty(t, enqueuedInboxes(e.enq))
		assert.Equal(t, 1, e.faults.reads["followers"])
		assert.Equal(t, 1, e.faults.reads["relays"])
	})
	t.Run("federation turned off", func(t *testing.T) {
		e := newRetryEnv(t, nil, nil)
		e.deliver.SetLocalFederationObserver(&localFederationObserverStub{})
		e.author.FederationStatus = model.FederationStatusOff
		e.hook.OnNoteCreated(e.quote, e.author)
		assert.Empty(t, enqueuedInboxes(e.enq))
		assert.Equal(t, 1, e.faults.reads["followers"])
		assert.Equal(t, 1, e.faults.reads["relays"])
	})
	t.Run("signer unreadable while the policy is checked", func(t *testing.T) {
		e := newRetryEnv(t, map[string]int{"user alice": 1}, nil)
		e.deliver.SetLocalFederationObserver(&localFederationObserverStub{})
		e.deliver.SetNoteRepo(e.notes)
		e.author.FederationStatus = model.FederationStatusOn
		e.hook.OnNoteCreated(e.quote, e.author)
		assert.ElementsMatch(t, quoteInboxes(), enqueuedInboxes(e.enq))
	})
}

// A quote approval may change without touching the note, so every attempt
// renders the note again.
func TestNoteDeliveryHook_RendersOnEveryAttempt(t *testing.T) {
	e := newRetryEnv(t, map[string]int{"user replied": 1}, nil)
	files := &flakyFiles{}
	e.renderer.SetFileResolver(files)
	e.quote.FileIDs = model.StringArray{"f1"}
	require.NoError(t, e.hook.SendNoteUpdate(e.quote, e.author))
	assert.Equal(t, 2, files.reads)
	files.reads = 0
	e.faults.reads["user replied"] = 0
	e.hook.OnNoteCreated(e.quote, e.author)
	assert.Equal(t, 2, files.reads)
}
