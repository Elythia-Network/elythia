package server

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

type failingSensitiveChannelRepo struct {
	*testutil.MockChannelRepository
	err error
}

func (r *failingSensitiveChannelRepo) FindByID(string) (*model.Channel, error) { return nil, r.err }

// 無いチャンネルは「センシティブでない」と答え、DBの障害は答えずに返す (#4587)。
func TestSensitiveChannelLookup(t *testing.T) {
	repo := testutil.NewMockChannelRepository()
	repo.Channels["nsfw"] = &model.Channel{ID: "nsfw", IsSensitive: true}
	repo.Channels["sfw"] = &model.Channel{ID: "sfw"}
	l := &sensitiveChannelLookup{repo: repo}
	for id, want := range map[string]bool{"nsfw": true, "sfw": false, "missing": false, "": false} {
		got, err := l.IsSensitiveChannel(id)
		require.NoError(t, err, id)
		assert.Equal(t, want, got, id)
	}
	got, err := (&sensitiveChannelLookup{}).IsSensitiveChannel("nsfw")
	require.NoError(t, err)
	assert.False(t, got)

	dbErr := errors.New("db down")
	_, err = (&sensitiveChannelLookup{repo: &failingSensitiveChannelRepo{MockChannelRepository: repo, err: dbErr}}).IsSensitiveChannel("nsfw")
	assert.ErrorIs(t, err, dbErr)
}
