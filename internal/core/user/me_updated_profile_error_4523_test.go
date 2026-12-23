package user_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// meUpdated is not published when the profile read fails, since the frontend
// merges it into `$i` (#4523). The pin itself still succeeds.
func TestService_PinNote_SkipsMeUpdatedOnProfileReadError(t *testing.T) {
	svc, repo, noteRepo, _ := newFullSvc(t)
	repo.Users["u1"] = &model.User{ID: "u1", Username: "alice"}
	noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "u1"}
	pub := &stubMainStreamPublisher{}
	svc.SetMainStreamPublisher(pub)
	repo.FindProfileErr = errors.New("connection reset")

	require.NoError(t, svc.PinNote("u1", "n1"))
	assert.Empty(t, pub.calls)
}
