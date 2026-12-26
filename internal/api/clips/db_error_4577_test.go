package clips

import (
	"errors"
	"net/http"
	"testing"

	coreclip "github.com/elythia-network/elythia/internal/core/clip"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

type findFailClipRepo4577 struct {
	*testutil.MockClipRepository
}

func (findFailClipRepo4577) FindByID(string) (*model.Clip, error) { return nil, errDB4577 }

// A database failure must not read as "no such clip" (#4577).
func TestClips_DBFailureIs500(t *testing.T) {
	idGen, _ := id.NewGenerator("aidx")
	failing := NewHandler(coreclip.NewService(findFailClipRepo4577{testutil.NewMockClipRepository()},
		testutil.NewMockClipNoteRepository(), testutil.NewMockNoteRepository(), idGen, nil, nil),
		idGen, nil, nil, nil, nil, nil, nil)
	failing.SetFavoriteRepo(testutil.NewMockClipFavoriteRepository())
	missing, _, _ := newStubHandler(t)

	const body = `{"clipId":"cl1"}`
	t.Run("show", func(t *testing.T) {
		assert.Equal(t, http.StatusInternalServerError, postStubWithBody(t, failing.Show, body, "u1").Code)
		rec := postStubWithBody(t, missing.Show, body, "u1")
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "c3c5fe33-d62c-44d2-9ea5-d997703f5c20")
	})
	t.Run("favorite", func(t *testing.T) {
		assert.Equal(t, http.StatusInternalServerError, postStubWithBody(t, failing.Favorite, body, "u1").Code)
		rec := postStubWithBody(t, missing.Favorite, body, "u1")
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "4c2aaeae-80d8-4250-9606-26cb1fdb77a5")
	})
}
