package following

import (
	"errors"
	"net/http"
	"testing"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDB4577 = errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")

// A database failure must not read as "no such user": the client would treat
// the other side as gone (#4577). Missing users keep the endpoint's 400.
func TestFollowing_UserLookupDBFailureIs500(t *testing.T) {
	me := &model.User{ID: "me", Username: "me"}
	for _, tt := range []struct {
		name, notFoundID string
		handler          func(*Handler) echo.HandlerFunc
	}{
		{"create", "fcd2eef9-a9b2-4c4f-8624-038099e90aa5", func(h *Handler) echo.HandlerFunc { return h.Create }},
		{"delete", "5b12c78d-2b28-4dca-99d2-f56139b42ff8", func(h *Handler) echo.HandlerFunc { return h.Delete }},
		{"requests/accept", "66ce1645-d66c-46bb-8b79-96739af885bd", func(h *Handler) echo.HandlerFunc { return h.AcceptRequest }},
		{"requests/reject", "abc2ffa6-25b2-4380-ba99-321ff3a94555", func(h *Handler) echo.HandlerFunc { return h.RejectRequest }},
		{"requests/cancel", "4e68c551-fc4c-4e46-bb41-7d4a37bf9dab", func(h *Handler) echo.HandlerFunc { return h.CancelRequest }},
		{"invalidate", "b77e6ae6-a3e5-40da-9cc8-c240115479cc", func(h *Handler) echo.HandlerFunc { return h.Invalidate }},
		{"update", "14318698-f67e-492a-99da-5353a5ac52be", func(h *Handler) echo.HandlerFunc { return h.UpdateFollow }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, repo := newTestHandler(t)
			rec := postJSON(tt.handler(h), `{"userId":"ghost"}`, me)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), tt.notFoundID)

			repo.FindErr = errDB4577
			rec = postJSON(tt.handler(h), `{"userId":"ghost"}`, me)
			assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		})
	}
}
