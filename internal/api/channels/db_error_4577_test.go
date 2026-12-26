package channels

import (
	"errors"
	"net/http"
	"testing"

	corechannel "github.com/elythia-network/elythia/internal/core/channel"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

type existsFailFavoriteRepo struct {
	*testutil.MockChannelFavoriteRepository
}

func (existsFailFavoriteRepo) Exists(string, string) (bool, error) { return false, errDB4577 }

type existsFailMutingRepo struct {
	*testutil.MockChannelMutingRepository
}

func (existsFailMutingRepo) Exists(string, string) (bool, error) { return false, errDB4577 }

// A database failure must not read as "no such channel" or "not muting"
// (#4577). Missing channels keep the endpoint's 400.
func TestChannels_DBFailureIs500(t *testing.T) {
	const body = `{"channelId":"c1"}`
	endpoints := []struct {
		name, notFoundID string
		run              func(*Handler) (int, string)
	}{
		{"show", "6f6c314b-7486-4897-8966-c04a66a02923", func(h *Handler) (int, string) {
			rec := postStubWithBody(t, h.Show, body, "u1")
			return rec.Code, rec.Body.String()
		}},
		{"favorite", "4938f5f3-6167-4c04-9149-6607b7542861", func(h *Handler) (int, string) {
			rec := postStubWithBody(t, h.Favorite, body, "u1")
			return rec.Code, rec.Body.String()
		}},
		{"unfavorite", "353c68dd-131a-476c-aa99-88a345e83668", func(h *Handler) (int, string) {
			rec := postStubWithBody(t, h.Unfavorite, body, "u1")
			return rec.Code, rec.Body.String()
		}},
		{"mute/create", "7174361e-d58f-31d6-2e7c-6fb830786a3f", func(h *Handler) (int, string) {
			rec := postStubWithBody(t, h.MuteCreate, body, "u1")
			return rec.Code, rec.Body.String()
		}},
		{"mute/delete", "e7998769-6e94-d9c2-6b8f-94a527314aba", func(h *Handler) (int, string) {
			rec := postStubWithBody(t, h.MuteDelete, body, "u1")
			return rec.Code, rec.Body.String()
		}},
	}
	for _, ep := range endpoints {
		t.Run(ep.name+" lookup failure", func(t *testing.T) {
			idGen, _ := id.NewGenerator("aidx")
			h := NewHandler(corechannel.NewService(&findFailChannelRepo{testutil.NewMockChannelRepository()},
				testutil.NewMockChannelFollowingRepository(), testutil.NewMockNoteRepository(), idGen),
				idGen, nil, nil, nil, nil)
			h.SetFavoriteRepo(testutil.NewMockChannelFavoriteRepository())
			h.SetMutingRepo(testutil.NewMockChannelMutingRepository())
			code, body := ep.run(h)
			assert.Equal(t, http.StatusInternalServerError, code, body)
		})
		t.Run(ep.name+" missing channel stays 400", func(t *testing.T) {
			h, _, _, _ := newStubHandler(t)
			code, body := ep.run(h)
			assert.Equal(t, http.StatusBadRequest, code)
			assert.Contains(t, body, ep.notFoundID)
		})
	}

	t.Run("existence check failure", func(t *testing.T) {
		h, repo, favs, mutes := newStubHandler(t)
		repo.Channels["c1"] = &model.Channel{ID: "c1", Name: "ch"}
		h.SetFavoriteRepo(existsFailFavoriteRepo{favs})
		h.SetMutingRepo(existsFailMutingRepo{mutes})
		for _, ep := range endpoints {
			if ep.name == "show" || ep.name == "unfavorite" {
				continue // Existsを見ない
			}
			code, body := ep.run(h)
			assert.Equal(t, http.StatusInternalServerError, code, "%s: %s", ep.name, body)
		}
		favList, err := favs.ListByUser("u1")
		require.NoError(t, err)
		assert.Empty(t, favList, "must not write without knowing the current state")
		muteList, err := mutes.ListByUser("u1")
		require.NoError(t, err)
		assert.Empty(t, muteList, "must not write without knowing the current state")
	})
}
