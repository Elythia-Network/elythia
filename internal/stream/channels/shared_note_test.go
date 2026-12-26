package channels

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// The connections subscribed to a topic share one decode of a payload, and a
// different payload is decoded on its own.
func TestSharedNotes_OneDecodePerPayload(t *testing.T) {
	corpus := streamNoteCorpus()
	decodes := countPayloadDecodes(t)
	var ctxs []*stubContext
	for i := range 10 {
		ctx := newCtx(&model.User{ID: fmt.Sprintf("viewer%d", i)})
		ctx.followingSnap = map[string]bool{"author1": true}
		ctxs = append(ctxs, ctx)
		(&HomeTimelineChannel{ctx: ctx, filter: defaultNoteFilter()}).OnRedisEvent([]byte(corpus["plain"]))
	}
	assert.EqualValues(t, 1, decodes.Load())
	for _, ctx := range ctxs {
		require.Len(t, ctx.sentBody, 1)
		assert.Equal(t, corpus["plain"], string(ctx.sentBody[0].(json.RawMessage)))
		assert.Equal(t, 1, ctx.sentEncoded, "the body is not scanned again")
	}

	assert.Equal(t, "n1", newNoteView([]byte(corpus["plain"])).id())
	assert.EqualValues(t, 1, decodes.Load())
	assert.Equal(t, "n2", newNoteView([]byte(corpus["plainOther"])).id())
	assert.EqualValues(t, 2, decodes.Load())
}

// A payload that does not decode is not kept, and is sent as a RawMessage so
// that broken JSON is still rejected when it is encoded.
func TestSharedNotes_UndecodablePayload(t *testing.T) {
	decodes := countPayloadDecodes(t)
	for i := range 3 {
		v := newNoteView([]byte(`{"id":1}`))
		assert.Nil(t, v.n)
		assert.IsType(t, json.RawMessage(nil), v.message(v.raw))
		assert.EqualValues(t, i+1, decodes.Load())
	}
}

func TestSharedNotes_KeepsTheLatestPayloads(t *testing.T) {
	forgetSharedNotes()
	payload := func(i int) []byte { return fmt.Appendf(nil, `{"id":"p%03d"}`, i) }
	for i := range 3 * sharedNoteSlots {
		require.Equal(t, fmt.Sprintf("p%03d", i), newNoteView(payload(i)).id())
	}
	for i := range 3 * sharedNoteSlots {
		got := sharedNotes.get(payload(i))
		assert.Equal(t, i >= 2*sharedNoteSlots, got != nil, "payload %d", i)
	}
}

// Every channel, for every viewer, only reads the shared note: run with -race,
// and the decoded note is unchanged afterwards.
func TestSharedNotes_ChannelsDoNotModifyTheNote(t *testing.T) {
	for name, payload := range streamNoteCorpus() {
		raw := []byte(payload)
		var want streamNote
		if json.Unmarshal(raw, &want) != nil {
			continue
		}
		forgetSharedNotes()
		shared := newNoteView(raw).n
		require.NotNil(t, shared, name)

		var wg sync.WaitGroup
		for _, viewer := range streamNoteViewers() {
			for _, kind := range streamNoteChannelKinds() {
				wg.Go(func() { kind.build(viewer.build(), defaultNoteFilter()).OnRedisEvent(raw) })
			}
		}
		wg.Wait()

		require.Same(t, shared, newNoteView(raw).n, name)
		assert.Equal(t, &want, shared, name)
		assert.Equal(t, payload, string(raw), name)
	}
}
