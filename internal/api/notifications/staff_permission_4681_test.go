package notifications

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/core/notification"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A privilege that could not be read is not a lost one (#4681): the list fails
// and nothing is marked as read, instead of hiding the staff notifications.
func TestStaffNotifications_PermissionReadFailure(t *testing.T) {
	for name, call := range map[string]func(*Handler, *echo.Context) error{
		"show": (*Handler).Show, "grouped": (*Handler).Grouped,
	} {
		for _, typ := range []notification.Type{
			notification.TypeAbuseReport, notification.TypeEmojiApplicationReceived, notification.TypeSignupApplicationReceived,
		} {
			t.Run(name+" "+string(typ), func(t *testing.T) {
				h, svc := newTestHandler(t)
				wireAbuseLookup(h, false)
				wireEmojiApplicationLookup(h, "pending")
				wireSignupApplicationLookup(h, "pending")
				h.moderatorChecker = stubModeratorChecker{err: errors.New("connection refused")}
				_, err := svc.Create(context.Background(), notification.CreateInput{
					NotifieeID: "mod1", Type: typ, Extra: map[string]any{"reportId": "r1", "applicationId": "a1"},
				})
				require.NoError(t, err)

				c, rec := newJSONRequest(t, "/api/i/notifications", `{}`)
				setAuth(c, &model.User{ID: "mod1"})
				require.NoError(t, call(h, c))
				assert.Equal(t, http.StatusInternalServerError, rec.Code)
				assert.NotContains(t, rec.Body.String(), string(typ), "確かめられない通知を見せない")
				unread, err := svc.UnreadCount(context.Background(), "mod1")
				require.NoError(t, err)
				assert.EqualValues(t, 1, unread)
			})
		}
	}
}
