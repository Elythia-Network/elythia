package deliveryhealth

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/jsdate"
)

// failureDelta is a delta of one failure of host at at.
func failureDelta(host string, at time.Time) Delta {
	return Delta{
		Host:      host,
		ByClass:   map[OutcomeClass]int64{ClassSignatureFailed: 1},
		LastError: &LastError{At: jsdate.NewTime(at.UTC()), Class: ClassSignatureFailed, Message: "boom"},
	}
}

// TestStore_LastErrorsAreBounded pins that the lastError hash never stays
// above maxLastErrors hosts, that the oldest ones are dropped first, and that
// a hash that is not full is left alone.
func TestStore_LastErrorsAreBounded(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := context.Background()
	base := time.Unix(1_900_000_000, 0)
	key := s.lastErrorKey()

	mr.HSet(key, "unreadable.example", "{")
	deltas := make([]Delta, 0, maxLastErrors)
	for i := range maxLastErrors - 1 {
		deltas = append(deltas, failureDelta(fmt.Sprintf("h%d.example", i), base.Add(time.Duration(i)*time.Second)))
	}
	require.NoError(t, s.Flush(ctx, deltas))
	keys, err := mr.HKeys(key)
	require.NoError(t, err)
	require.Len(t, keys, maxLastErrors, "a hash at the limit was trimmed")

	// 古い名前でも、また失敗すれば新しい記録になって残る。
	latest := base.Add(24 * time.Hour)
	require.NoError(t, s.Flush(ctx, []Delta{failureDelta("h0.example", latest), failureDelta("new.example", latest)}))
	keys, err = mr.HKeys(key)
	require.NoError(t, err)
	assert.Len(t, keys, lastErrorsKept)
	assert.Contains(t, keys, "new.example")
	assert.Contains(t, keys, "h0.example")
	assert.Contains(t, keys, fmt.Sprintf("h%d.example", maxLastErrors-2))
	assert.NotContains(t, keys, "h1.example")
	assert.NotContains(t, keys, "unreadable.example")
}

// TestStore_LastErrorTTLFollowsFailures pins that a flush without failures
// does not keep the lastError hash alive.
func TestStore_LastErrorTTLFollowsFailures(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.Flush(ctx, []Delta{failureDelta("a.example", time.Now())}))
	assert.Equal(t, lastErrorTTL, mr.TTL(s.lastErrorKey()))

	mr.FastForward(lastErrorTTL / 2)
	require.NoError(t, s.Flush(ctx, []Delta{{Host: "b.example", ByClass: map[OutcomeClass]int64{ClassSuccess: 1}}}))
	assert.Equal(t, lastErrorTTL/2, mr.TTL(s.lastErrorKey()), "a flush without failures extended the TTL")
}

// TestStore_TrimLastErrorsReportsFailure pins that a trim that cannot read the
// hash says so.
func TestStore_TrimLastErrorsReportsFailure(t *testing.T) {
	s, mr := newTestStore(t)
	require.NoError(t, mr.Set(s.lastErrorKey(), "not a hash"))
	assert.Error(t, s.trimLastErrors(context.Background()))
}

// TestAggregator_IgnoresImpossibleHosts pins that a value that cannot be a
// host name does not become a hash field.
func TestAggregator_IgnoresImpossibleHosts(t *testing.T) {
	a := NewAggregator(0)
	longest := strings.Repeat("a", 253) + ":65535"
	for _, host := range []string{"", longest + "0", "a|b.example"} {
		a.Record(host, Outcome{Class: ClassSignatureFailed})
	}
	assert.Empty(t, a.Drain())

	a.Record(longest, Outcome{Class: ClassSignatureFailed})
	assert.Len(t, a.Drain(), 1)
}
