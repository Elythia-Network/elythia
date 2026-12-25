package channels

import (
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A local public note of the viewer or of a followee is published to both
// topics the channel subscribes to, and must reach the client once.
func TestHybridTimeline_SendsNoteOfBothTopicsOnce(t *testing.T) {
	ctx := newCtx(&model.User{ID: "alice"})
	ch := NewHybridTimeline(ctx)
	require.NoError(t, ch.Init(nil))

	ch.OnRedisEvent([]byte(`{"id":"n1","userId":"bob"}`))
	ch.OnRedisEvent([]byte(`{"id":"n2","userId":"bob"}`))
	ch.OnRedisEvent([]byte(`{"id":"n1","userId":"bob"}`))
	ch.OnRedisEvent([]byte(`{"id":"n2","userId":"bob"}`))
	assert.Len(t, ctx.sentType, 2)
}

// A copy the filters dropped must not suppress the other copy.
func TestHybridTimeline_DroppedCopyDoesNotSuppressTheOther(t *testing.T) {
	ctx := newCtx(&model.User{ID: "alice"})
	ch := NewHybridTimeline(ctx)
	require.NoError(t, ch.Init(nil))
	payload := []byte(`{"id":"n1","userId":"bob","replyId":"p1","reply":{"userId":"carol","visibility":"public"}}`)

	ctx.followingSnap = map[string]bool{"bob": false}
	ch.OnRedisEvent(payload)
	require.Empty(t, ctx.sentType, "withReplies の無いフォローなので返信は落ちる")

	ctx.followingSnap = map[string]bool{"bob": true}
	ch.OnRedisEvent(payload)
	assert.Len(t, ctx.sentType, 1)
}

func TestRecentIDs_ForgetsTheOldestBeyondTheCap(t *testing.T) {
	var r recentIDs
	id := func(i int) string { return fmt.Sprintf("n%d", i) }
	for i := range recentIDsCap {
		require.True(t, r.add(id(i)))
	}
	assert.False(t, r.add(id(0)))

	// 上限を超えたら、古いものから 1 つずつ忘れる。
	require.True(t, r.add("extra1"))
	require.True(t, r.add("extra2"))
	assert.Len(t, r.seen, recentIDsCap)
	assert.False(t, r.add(id(2)))
	assert.False(t, r.add("extra1"))
	assert.True(t, r.add(id(0)))
	assert.True(t, r.add(id(1)))
	assert.Len(t, r.seen, recentIDsCap)
}
