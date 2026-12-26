package channels

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corechannel "github.com/elythia-network/elythia/internal/core/channel"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingChannelRepo counts the channel reads.
type countingChannelRepo struct {
	*testutil.MockChannelRepository
	calls int
	err   error
}

func (r *countingChannelRepo) FindByID(id string) (*model.Channel, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.MockChannelRepository.FindByID(id)
}

// FindByIDs returns the rows in reverse, as SQL promises no order.
func (r *countingChannelRepo) FindByIDs(ids []string) ([]*model.Channel, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	rows, err := r.MockChannelRepository.FindByIDs(ids)
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, err
}

// orderedFavorites / orderedMutings list the rows in a fixed order.
type orderedFavorites struct {
	*testutil.MockChannelFavoriteRepository
	ids []string
}

func (r orderedFavorites) ListByUser(string) ([]*model.ChannelFavorite, error) {
	out := []*model.ChannelFavorite{}
	for _, id := range r.ids {
		out = append(out, &model.ChannelFavorite{UserID: "u1", ChannelID: id})
	}
	return out, nil
}

type orderedMutings struct {
	*testutil.MockChannelMutingRepository
	ids []string
}

func (r orderedMutings) ListByUser(string) ([]*model.ChannelMuting, error) {
	out := []*model.ChannelMuting{}
	for _, id := range r.ids {
		out = append(out, &model.ChannelMuting{UserID: "u1", ChannelID: id})
	}
	return out, nil
}

// my-favorites と mute/list は、チャンネルを件数によらず1回で引き、お気に入り・
// ミュートの順のまま返す。消えたチャンネルは飛ばす。
func TestChannelLists_ReadChannelsOnce(t *testing.T) {
	setup := func(n int) (*Handler, *countingChannelRepo, []string) {
		repo := &countingChannelRepo{MockChannelRepository: testutil.NewMockChannelRepository()}
		ids, want := []string{}, []string{}
		for i := range n {
			id := fmt.Sprintf("ch%02d", (i*7)%n)
			repo.Channels[id] = &model.Channel{ID: id, Name: id}
			ids = append(ids, id, "gone"+id)
			want = append(want, id)
		}
		idGen, err := id.NewGenerator("aidx")
		require.NoError(t, err)
		svc := corechannel.NewService(repo, testutil.NewMockChannelFollowingRepository(), testutil.NewMockNoteRepository(), idGen)
		h := NewHandler(svc, idGen, nil, nil, nil, nil)
		h.SetFavoriteRepo(orderedFavorites{testutil.NewMockChannelFavoriteRepository(), ids})
		h.SetMutingRepo(orderedMutings{testutil.NewMockChannelMutingRepository(), ids})
		return h, repo, want
	}
	for _, ep := range []string{"my-favorites", "mute/list"} {
		run := func(h *Handler) (int, []byte) {
			fn := h.MyFavorites
			if ep == "mute/list" {
				fn = h.MuteList
			}
			rec := postStubWithBody(t, fn, `{}`, "u1")
			return rec.Code, rec.Body.Bytes()
		}
		for _, n := range []int{0, 2, 15} {
			h, repo, want := setup(n)
			code, body := run(h)
			require.Equal(t, http.StatusOK, code, ep)
			rows := []map[string]any{}
			require.NoError(t, json.Unmarshal(body, &rows))
			got := []string{}
			for _, r := range rows {
				got = append(got, r["id"].(string))
			}
			assert.Equal(t, want, got, ep)
			assert.Equal(t, 1, repo.calls, "%s n=%d", ep, n)
		}
		// 障害を、空の一覧と区別できるようにする。
		h, repo, _ := setup(2)
		repo.err = errDB4577
		code, _ := run(h)
		assert.Equal(t, http.StatusInternalServerError, code, ep)
	}
}
