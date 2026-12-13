package processors

import (
	"errors"
	"fmt"
	"testing"

	"github.com/elythia-network/elythia/internal/core/federation"
	"github.com/elythia-network/elythia/internal/core/federrlog"
	"github.com/elythia-network/elythia/internal/queue/driver"

	"github.com/stretchr/testify/assert"
)

// 個人の inbox の path から持ち主を読む。共有の inbox と、形の違う path は空 (#4419)。
func TestInboxOwnerID(t *testing.T) {
	cases := map[string]string{
		"/users/u1/inbox":      "u1",
		"/users/u1/inbox?x=1":  "u1",
		"/users/u1/inbox#frag": "u1",
		"/inbox":               "",
		"/users//inbox":        "",
		"/users/a/b/inbox":     "",
		"/users/u1/outbox":     "",
		"/notes/u1/inbox":      "",
		"":                     "",
	}
	for path, want := range cases {
		assert.Equal(t, want, inboxOwnerID(path), path)
	}
}

// 理由を付けても文と errors.Is は変わらない。付いていなければ fallback。
func TestReasonError(t *testing.T) {
	base := errors.New("base")
	err := withReason("r", base)
	assert.Equal(t, "base", err.Error())
	assert.ErrorIs(t, err, base)
	assert.Equal(t, "r", reasonOf(err, "f"))
	assert.Equal(t, "f", reasonOf(base, "f"))
	assert.NoError(t, withReason("r", nil))
}

// 呼び出し側が再試行か破棄かを決めるのに見る sentinel は、理由を付けた後も
// errors.Is で読め、文も変わらない (#4419)。
func TestReasonErrorKeepsSentinels(t *testing.T) {
	for _, sentinel := range []error{
		federation.ErrLookupUnavailable,
		federation.ErrHostNotAllowed,
		federation.ErrLocalActor,
		federation.ErrObjectHostMismatch,
		driver.ErrSkipRetry,
	} {
		inner := fmt.Errorf("resolve actor: %w", sentinel)
		err := withReason(federrlog.ReasonKeyFetchFailed, inner)
		assert.ErrorIs(t, err, sentinel)
		assert.Equal(t, inner.Error(), err.Error())
		var re *reasonError
		assert.True(t, errors.As(fmt.Errorf("outer: %w", err), &re), "包まれても理由を読める")
		assert.Equal(t, federrlog.ReasonKeyFetchFailed, reasonOf(fmt.Errorf("outer: %w", err), ""))
	}
}
