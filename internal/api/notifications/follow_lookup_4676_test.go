package notifications

import (
	"errors"
	"net/http"
	"testing"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notification"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flakyFollows fails the follow lookup while err is set.
type flakyFollows struct {
	*testutil.MockFollowingRepository
	err error
}

func (f *flakyFollows) FilterFollowingsFromAnchor(anchorID string, ids []string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.MockFollowingRepository.FilterFollowingsFromAnchor(anchorID, ids)
}

// A followers-only note whose visibility could not be judged must not be dropped
// as an invisible one: the page is marked as read once it is returned (#4676).
func TestNotifications_FollowLookupFailureIs500(t *testing.T) {
	for _, route := range followRequestLookupRoutes {
		t.Run(route.name, func(t *testing.T) {
			h, svc, userRepo, noteRepo := groupedHandler(t)
			follows := &flakyFollows{MockFollowingRepository: testutil.NewMockFollowingRepository(), err: errors.New("db down")}
			require.NoError(t, follows.Create(&model.Following{ID: "f1", FollowerID: "alice", FolloweeID: "bob"}))
			h.SetQueryService(corenote.NewQueryService(noteRepo, follows))
			bob := &model.User{ID: "bob", Username: "bob"}
			userRepo.Users["bob"] = bob
			noteRepo.Notes["n1"] = &model.Note{ID: "n1", UserID: "bob", User: bob, Visibility: model.NoteVisibilityFollowers}
			_, err := svc.Create(t.Context(), notification.CreateInput{NotifieeID: "alice", NotifierID: "bob", Type: notification.TypeNote, NoteID: "n1"})
			require.NoError(t, err)

			serve := func() (int, string) {
				c, rec := newJSONRequest(t, route.path, `{"markAsRead":false}`)
				setAuth(c, &model.User{ID: "alice"})
				handler := h.Show
				if route.grouped {
					handler = h.Grouped
				}
				require.NoError(t, handler(c))
				return rec.Code, rec.Body.String()
			}
			code, body := serve()
			assert.Equal(t, http.StatusInternalServerError, code, body)
			follows.err = nil
			code, body = serve()
			assert.Equal(t, http.StatusOK, code)
			assert.Contains(t, body, `"n1"`)
		})
	}
}
