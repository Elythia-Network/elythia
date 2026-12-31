package charts

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/server/middleware"
)

// 読めなかったときの 500 は、匿名の GET でも public にしない (#3593、#4666)。
func TestRetention_FailureIsNotPublic(t *testing.T) {
	get := func(repo *stubRetentionRepo, wantStatus int) string {
		h := NewHandler(Charts{})
		h.SetRetentionRepo(repo)
		e := echo.New()
		e.GET("/api/retention", h.Retention, middleware.APICacheControl())
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/retention", nil))
		assert.Equal(t, wantStatus, rec.Code)
		return rec.Header().Get(echo.HeaderCacheControl)
	}
	assert.Equal(t, "public, max-age=3600", get(&stubRetentionRepo{rows: []*model.RetentionAggregation{}}, http.StatusOK))
	assert.Empty(t, get(&stubRetentionRepo{err: errors.New("boom")}, http.StatusInternalServerError))
}
