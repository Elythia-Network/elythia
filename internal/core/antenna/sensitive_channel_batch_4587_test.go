package antenna

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
)

// countingSensitiveChannels counts the channel lookups.
type countingSensitiveChannels struct {
	sensitive map[string]bool
	calls     int
	// failures is the number of leading calls that fail.
	failures int
}

func (c *countingSensitiveChannels) IsSensitiveChannel(id string) (bool, error) {
	c.calls++
	if c.calls <= c.failures {
		return false, errors.New("db down")
	}
	return c.sensitive[id], nil
}

// チャンネルがセンシティブかどうかは、アンテナの数によらず、ノート1件につき1回だけ
// 引く (#4587)。
func TestMatchNote_SensitiveChannelIsLookedUpOncePerNote(t *testing.T) {
	for _, sensitive := range []bool{true, false} {
		for _, n := range []int{2, 10} {
			svc, _ := newSvc(t)
			channels := &countingSensitiveChannels{sensitive: map[string]bool{"ch": sensitive}}
			svc.SetSensitiveChannelLookup(channels)
			text, ch := "hi", "ch"
			note := &model.Note{ID: "n1", UserID: "author", Text: &text, ChannelID: &ch, Visibility: model.NoteVisibilityPublic}
			author := &model.User{ID: "author", Username: "alice"}

			memo := newMatchMemo()
			for i := range n {
				a := makeAntenna(t, fmt.Sprintf("a%d", i), "owner", [][]string{{"hi"}})
				a.ExcludeNotesInSensitiveChannel = true
				assert.Equal(t, !sensitive, svc.matchNote(a, note, author, memo))
			}
			assert.Equal(t, 1, channels.calls, "アンテナ%d件", n)
		}
	}
}

func TestMatchMemo_SensitiveChannelKeyAndNil(t *testing.T) {
	svc, _ := newSvc(t)
	var none *matchMemo
	assert.False(t, none.isSensitiveChannel(svc, "nsfw"), "引く先が無ければセンシティブとしない")

	svc.SetSensitiveChannelLookup(&countingSensitiveChannels{sensitive: map[string]bool{"nsfw": true}})
	assert.True(t, none.isSensitiveChannel(svc, "nsfw"))
	memo := newMatchMemo()
	assert.True(t, memo.isSensitiveChannel(svc, "nsfw"))
	assert.False(t, memo.isSensitiveChannel(svc, "sfw"), "チャンネルごとに答える")
}

// 引けなかった答えは覚えず、次のアンテナで引き直す。
func TestMatchMemo_SensitiveChannelFailureIsNotRemembered(t *testing.T) {
	svc, _ := newSvc(t)
	channels := &countingSensitiveChannels{sensitive: map[string]bool{"nsfw": true}, failures: 2}
	svc.SetSensitiveChannelLookup(channels)
	var none *matchMemo
	assert.False(t, none.isSensitiveChannel(svc, "nsfw"))
	memo := newMatchMemo()
	assert.False(t, memo.isSensitiveChannel(svc, "nsfw"), "引けないあいだはセンシティブとしない")
	assert.True(t, memo.isSensitiveChannel(svc, "nsfw"))
	assert.True(t, memo.isSensitiveChannel(svc, "nsfw"))
	assert.Equal(t, 3, channels.calls)
}
