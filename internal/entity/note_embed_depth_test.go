package entity

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
)

// embedTestNote returns a note by a remote user on host whose text uses the
// custom emoji `e` and which has one `:e@host:` reaction.
func embedTestNote(id, host string) *model.Note {
	return &model.Note{
		ID: id, UserID: "u-" + id, UserHost: &host, Visibility: model.NoteVisibilityPublic,
		Emojis:    []string{"e"},
		Reactions: datatypes.JSON(`{":e@` + host + `:": 1}`),
		User:      &model.User{ID: "u-" + id, Username: "u", Host: &host, Emojis: []string{"e"}},
	}
}

// embedTestTree returns boost → quote → {quoted (renote.renote), parent
// (renote.reply)}, plus relations below them that the packer does not embed.
func embedTestTree() *model.Note {
	boost := embedTestNote("boost", "h0.example")
	quote := embedTestNote("quote", "h1.example")
	quoted := embedTestNote("quoted", "h2.example")
	parent := embedTestNote("parent", "h3.example")
	quoted.Renote = embedTestNote("tooDeep", "deep.example")
	parent.Reply = embedTestNote("replyOfReply", "deep.example")
	boost.Renote, quote.Renote, quote.Reply = quote, quoted, parent
	return boost
}

// 応答に埋め込むノートは、2段目 (renote.renote / renote.reply) もインスタンスと絵文字と
// バッファ中のリアクションが解決される。埋め込まないノートの分は引かない。
func TestPackNotes_ResolvesDepthTwoEmbeds(t *testing.T) {
	hosts := []string{"h0.example", "h1.example", "h2.example", "h3.example"}
	newLookups := func() (*stubInstanceLookup, *stubEmojiLookup) {
		inst := &stubInstanceLookup{data: map[string]*model.Instance{}}
		emoji := &stubEmojiLookup{data: map[string][]*model.Emoji{}}
		for _, h := range append([]string{"deep.example"}, hosts...) {
			inst.data[h] = &model.Instance{Host: h}
			emoji.data[h] = []*model.Emoji{{Name: "e", Host: &h, PublicURL: "https://" + h + "/e.png"}}
		}
		return inst, emoji
	}
	reader := &stubBufferedReader{data: map[string]map[string]int64{
		"quoted": {":e@h2.example:": 2},
		"parent": {":e@h3.example:": 3},
	}}
	ctx := context.Background()
	packs := map[string]func(*stubInstanceLookup, *stubEmojiLookup) NoteEntity{
		"PackNotes": func(i *stubInstanceLookup, e *stubEmojiLookup) NoteEntity {
			return currentPacker().PackNotes(ctx, []*model.Note{embedTestTree()}, newTestIDGen(t), i, e, reader)[0]
		},
		"PackNoteWithInstance": func(i *stubInstanceLookup, e *stubEmojiLookup) NoteEntity {
			return currentPacker().PackNoteWithInstance(ctx, embedTestTree(), newTestIDGen(t), i, e, reader)
		},
	}
	for name, pack := range packs {
		t.Run(name, func(t *testing.T) {
			inst, emoji := newLookups()
			got := pack(inst, emoji)
			require.NotNil(t, got.Renote)
			require.NotNil(t, got.Renote.Renote)
			require.NotNil(t, got.Renote.Reply)
			for host, n := range map[string]*NoteEntity{
				hosts[0]: &got, hosts[1]: got.Renote, hosts[2]: got.Renote.Renote, hosts[3]: got.Renote.Reply,
			} {
				url := "https://" + host + "/e.png"
				assert.NotNil(t, n.User.Instance, host)
				assert.Equal(t, map[string]string{"e": url}, n.User.Emojis, host)
				require.NotNil(t, n.Emojis, host)
				assert.Equal(t, map[string]string{"e": url}, *n.Emojis, host)
				assert.Equal(t, map[string]string{"e@" + host: url}, n.ReactionEmojis, host)
			}
			assert.Equal(t, 3, got.Renote.Renote.ReactionCount)
			assert.Equal(t, 4, got.Renote.Reply.ReactionCount)

			assert.Nil(t, got.Renote.Renote.Renote)
			assert.Nil(t, got.Renote.Reply.Reply)
			require.Len(t, inst.calls, 1, "one batch for the whole page")
			assert.ElementsMatch(t, hosts, inst.calls[0], "hosts of notes that are not embedded must not be looked up")
		})
	}
}

// embedPollVoteLookup returns choice 0 for every requested note.
type embedPollVoteLookup struct{ queried []string }

func (s *embedPollVoteLookup) FindByUserAndNoteIDs(_ string, noteIDs []string) (map[string][]int, error) {
	s.queried = append(s.queried, noteIDs...)
	out := map[string][]int{}
	for _, id := range noteIDs {
		out[id] = []int{0}
	}
	return out, nil
}

func TestNoteFieldResolver_ResolvesDepthTwoEmbeds(t *testing.T) {
	channels := &stubChannelLookup{channels: map[string]*model.Channel{}}
	reactions := &countingReactionLookup{rows: map[string]*model.NoteReaction{}}
	votes := &embedPollVoteLookup{}
	mk := func(id string) *NoteEntity {
		ch := "ch-" + id
		channels.channels[ch] = &model.Channel{ID: ch, Name: id}
		reactions.rows[id] = &model.NoteReaction{NoteID: id, Reaction: "👍"}
		return &NoteEntity{ID: id, ChannelID: &ch, ReactionCount: 1, Poll: &PollEntity{Choices: []PollChoice{{Text: "a"}}}}
	}
	boost, quote, quoted, parent := mk("boost"), mk("quote"), mk("quoted"), mk("parent")
	boost.Renote, quote.Renote, quote.Reply = quote, quoted, parent
	notes := []NoteEntity{*boost}

	r := NewNoteFieldResolver(currentPacker(), nil, reactions, channels, makeIDGen(t))
	r.SetPollVoteLookup(votes)
	r.ResolveViewerFields(notes, &model.User{ID: "viewer"})

	for _, n := range []*NoteEntity{&notes[0], quote, quoted, parent} {
		require.NotNil(t, n.Channel, n.ID)
		assert.Equal(t, n.ID, n.Channel.Name)
		assert.True(t, n.Poll.Choices[0].IsVoted, n.ID)
	}
	for _, n := range []*NoteEntity{&notes[0], quote, quoted} {
		assert.NotNil(t, n.MyReaction, n.ID)
	}
	// 返信先はどの深さでもmyReactionを出さず、引きもしない (#1816)。
	assert.Nil(t, parent.MyReaction)
	assert.ElementsMatch(t, []string{"boost", "quote", "quoted"}, reactions.queriedID)
	assert.ElementsMatch(t, []string{"boost", "quote", "quoted", "parent"}, votes.queried)
}
