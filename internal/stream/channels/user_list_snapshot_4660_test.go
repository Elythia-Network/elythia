package channels

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scriptedMemberships is a UserListLookup whose reads run onRead first and fail
// while failing is set. The retries read it from another goroutine, so tests
// change it through set.
type scriptedMemberships struct {
	mu sync.Mutex
	stubMembershipLookup
	failing bool
	reads   int
	onRead  func()
}

func (s *scriptedMemberships) ListMembers(string) ([]*model.UserListMembership, error) {
	s.mu.Lock()
	s.reads++
	// 読んだ時点の行を返す。onRead の間の変更は、結果に入らない。
	rows, onRead, failing := slices.Clone(s.members), s.onRead, s.failing
	s.mu.Unlock()
	if onRead != nil {
		onRead()
	}
	if failing {
		return nil, errors.New("connection refused")
	}
	return rows, nil
}

func (s *scriptedMemberships) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *scriptedMemberships) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func newScriptedMemberships(members ...*model.UserListMembership) *scriptedMemberships {
	return &scriptedMemberships{stubMembershipLookup: stubMembershipLookup{ownerID: "alice", members: members}}
}

// deliversReplyOf reports whether a reply of userID to a third person reaches
// the client.
func deliversReplyOf(ctx *stubContext, ch interface{ OnRedisEvent([]byte) }, userID string) bool {
	before := len(ctx.sentType)
	ch.OnRedisEvent([]byte(`{"id":"n1","userId":"` + userID + `","visibility":"public","reply":{"userId":"dave","visibility":"public"}}`))
	return len(ctx.sentType) > before
}

// A failed read must not leave every member without withReplies until the
// client subscribes again.
func TestUserList_ReloadsMembershipsAfterFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(prev)

		ctx := newCtx(&model.User{ID: "alice"})
		lookup := newScriptedMemberships(&model.UserListMembership{UserID: "carol", WithReplies: true})
		lookup.failing = true
		ch := NewUserListFactory(lookup).New(ctx)
		require.NoError(t, ch.Init(json.RawMessage(`{"listId":"l1"}`)))
		defer ch.Dispose()
		assert.Equal(t, []string{"userListStream:l1", "userListTimeline:l1"}, ctx.subs, "the subscription stays")
		assert.False(t, deliversReplyOf(ctx, ch, "carol"))

		// 失敗が続く間は、待つ時間を延ばしながら読み直す。
		var waits []time.Duration
		last := time.Now()
		lookup.set(func() {
			lookup.onRead = func() {
				waits = append(waits, time.Since(last))
				last = time.Now()
			}
		})
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		require.Greater(t, len(waits), 6)
		for i, wait := range waits {
			base := min(membershipReloadMin<<min(i, 10), membershipReloadMax)
			assert.GreaterOrEqual(t, wait, base, "wait %d", i)
			assert.Less(t, wait, base+base/2, "wait %d", i)
			assert.NotEqual(t, base, wait, "wait %d must be spread", i)
		}
		assert.Equal(t, 1, strings.Count(logs.String(), "cannot read the memberships"), "logged once per subscription")

		lookup.set(func() { lookup.failing = false })
		time.Sleep(2 * membershipReloadMax)
		synctest.Wait()
		assert.True(t, deliversReplyOf(ctx, ch, "carol"))

		// 読めた後は読み直さない。
		reads := lookup.readCount()
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.Equal(t, reads, lookup.readCount())
	})
}

// Events that arrive while the first read has not succeeded yet take effect at
// once, and the later read must not undo them. A member the read does not find
// is gone.
func TestUserList_EventsBeforeReloadStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := newCtx(&model.User{ID: "alice"})
		lookup := newScriptedMemberships(
			&model.UserListMembership{UserID: "bob", WithReplies: false},
			&model.UserListMembership{UserID: "carol", WithReplies: true},
		)
		lookup.failing = true
		ch := NewUserListFactory(lookup).New(ctx)
		require.NoError(t, ch.Init(json.RawMessage(`{"listId":"l1"}`)))
		defer ch.Dispose()

		// 行は、イベントが流れる前に書き終わっている。
		lookup.set(func() {
			lookup.members = []*model.UserListMembership{
				{UserID: "bob", WithReplies: true},
				{UserID: "carol", WithReplies: false},
			}
		})
		ch.OnRedisEvent([]byte(`{"type":"userUpdated","body":{"id":"bob","withReplies":true}}`))
		ch.OnRedisEvent([]byte(`{"type":"userUpdated","body":{"id":"carol","withReplies":false}}`))
		ch.OnRedisEvent([]byte(`{"type":"userUpdated","body":{"id":"erin","withReplies":true}}`))
		assert.True(t, deliversReplyOf(ctx, ch, "bob"))

		lookup.set(func() { lookup.failing = false })
		time.Sleep(2 * membershipReloadMin)
		synctest.Wait()
		require.Equal(t, 2, lookup.readCount())
		assert.True(t, deliversReplyOf(ctx, ch, "bob"))
		assert.False(t, deliversReplyOf(ctx, ch, "carol"))
		assert.False(t, deliversReplyOf(ctx, ch, "erin"))
	})
}

// A change made right after the rows were read is not in the result, so its
// event must already be subscribed to and win over the result.
func TestUserList_ChangeDuringReadIsKept(t *testing.T) {
	for _, retried := range []bool{false, true} {
		name := "first read"
		if retried {
			name = "retried read"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := newCtx(&model.User{ID: "alice"})
				lookup := newScriptedMemberships(
					&model.UserListMembership{UserID: "bob", WithReplies: false},
					&model.UserListMembership{UserID: "carol", WithReplies: true},
					&model.UserListMembership{UserID: "erin", WithReplies: true},
					&model.UserListMembership{UserID: "frank", WithReplies: true},
				)
				ch := NewUserListFactory(lookup).New(ctx)
				publish := func() {
					if !slices.Contains(ctx.subs, "userListStream:l1") {
						return // 購読していなければ届かない
					}
					for _, ev := range []string{
						`{"type":"userUpdated","body":{"id":"bob","withReplies":true}}`,
						`{"type":"userRemoved","body":{"id":"carol"}}`,
						`{"type":"userRemoved","body":{"id":"erin"}}`,
						`{"type":"userAdded","body":{"id":"erin"}}`,
					} {
						ch.OnRedisEvent([]byte(ev))
					}
				}
				if retried {
					lookup.failing = true
				} else {
					lookup.onRead = publish
				}
				require.NoError(t, ch.Init(json.RawMessage(`{"listId":"l1"}`)))
				defer ch.Dispose()
				if retried {
					lookup.set(func() { lookup.failing, lookup.onRead = false, publish })
					time.Sleep(2 * membershipReloadMin)
					synctest.Wait()
					require.Equal(t, 2, lookup.readCount())
				}

				assert.True(t, deliversReplyOf(ctx, ch, "bob"), "withReplies was turned on")
				assert.False(t, deliversReplyOf(ctx, ch, "carol"), "carol was removed")
				assert.False(t, deliversReplyOf(ctx, ch, "erin"), "erin was added again, without withReplies")
				assert.True(t, deliversReplyOf(ctx, ch, "frank"), "frank did not change")
			})
		})
	}
}

// After the channel is disposed nothing reads the list again, whether the retry
// is still waiting or a read is running.
func TestUserList_DisposeStopsReloading(t *testing.T) {
	for _, duringRead := range []bool{false, true} {
		name := "while waiting"
		if duringRead {
			name = "while reading"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				lookup := newScriptedMemberships()
				lookup.failing = true
				ch := NewUserListFactory(lookup).New(newCtx(&model.User{ID: "alice"}))
				if duringRead {
					lookup.onRead = ch.Dispose
				}
				require.NoError(t, ch.Init(json.RawMessage(`{"listId":"l1"}`)))
				if !duringRead {
					ch.Dispose()
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				assert.Equal(t, 1, lookup.readCount())
			})
		})
	}
}
