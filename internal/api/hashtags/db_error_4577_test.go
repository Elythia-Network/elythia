package hashtags_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hashtags/show must not answer a database failure with NO_SUCH_HASHTAG
// (#4577).
func TestShow_DBFailureIs500(t *testing.T) {
	rec := doPost(newHandler().Show, `{"tag":"nosuchtag4577"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "NO_SUCH_HASHTAG")

	rec = doPost(brokenHandler().Show, `{"tag":"nosuchtag4577"}`)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}
