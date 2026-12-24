package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// email-address/available is gone: it answers like any unknown endpoint and
// says nothing about the address.
func TestRouter_EmailAddressAvailableIsGone(t *testing.T) {
	srv := newServerWithTrustProxy(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/email-address/available",
		strings.NewReader(`{"emailAddress":"someone@example.com"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	srv.echo.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{}`, rec.Body.String())

	// /api.json also leaves it out (it lists the routes the server has).
	rec = httptest.NewRecorder()
	srv.echo.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api.json", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var doc struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	assert.Contains(t, doc.Paths, "/username/available")
	assert.NotContains(t, doc.Paths, "/email-address/available")
}
