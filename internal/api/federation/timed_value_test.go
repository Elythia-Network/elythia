package federation

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingFollows counts the COUNTs of federation/stats.
type countingFollows struct {
	repository.FollowingRepository
	calls  int
	subErr error
	pubErr error
}

func (r *countingFollows) CountRemoteFollowees() (int64, error) {
	r.calls++
	if r.subErr != nil {
		return 0, r.subErr
	}
	return r.FollowingRepository.CountRemoteFollowees()
}

func (r *countingFollows) CountRemoteFollowers() (int64, error) {
	r.calls++
	if r.pubErr != nil {
		return 0, r.pubErr
	}
	return r.FollowingRepository.CountRemoteFollowers()
}

// 認証なしで呼べるので、要求のたびに following を数えない (#4584)。
func TestStats_ReusesTheCounts(t *testing.T) {
	h, _ := newHandler(t)
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	follows := &countingFollows{FollowingRepository: seedFollowCounts(t, 3, 2)}
	h.SetFollowingRepo(follows)
	ok := func(calls int) {
		t.Helper()
		rec := postBody(h.Stats, `{}`)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"otherFollowersCount":3`)
		assert.Contains(t, rec.Body.String(), `"otherFollowingCount":2`)
		assert.Equal(t, calls, follows.calls)
	}

	// 失敗は覚えない。
	follows.subErr = errors.New("db down")
	require.Equal(t, http.StatusInternalServerError, postBody(h.Stats, `{}`).Code)
	follows.subErr, follows.pubErr = nil, errors.New("db down")
	require.Equal(t, http.StatusInternalServerError, postBody(h.Stats, `{}`).Code)
	follows.pubErr, follows.calls = nil, 0

	ok(2)
	now = now.Add(publicTotalsTTL - time.Nanosecond)
	ok(2)
	now = now.Add(time.Nanosecond)
	ok(4)
	h.DropLocal()
	ok(6)
}

func TestPeers_ReusesTheList(t *testing.T) {
	h, repo := newHandler(t)
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	require.NoError(t, repo.Create(&model.Instance{ID: "i1", Host: "alpha.example"}))

	// 失敗は覚えない。
	repo.ListPeerHostsErr = errors.New("db down")
	require.Equal(t, http.StatusInternalServerError, getStub(h.Peers).Code)
	repo.ListPeerHostsErr = nil

	first := getStub(h.Peers)
	assert.Equal(t, "[\"alpha.example\"]\n", first.Body.String())
	assert.Contains(t, first.Header().Get("Content-Type"), "application/json")
	require.NoError(t, repo.Create(&model.Instance{ID: "i2", Host: "beta.example"}))
	pretty := httptest.NewRecorder()
	require.NoError(t, h.Peers(echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/?pretty", nil), pretty)))
	assert.Equal(t, "[\n  \"alpha.example\"\n]\n", pretty.Body.String())
	now = now.Add(publicTotalsTTL - time.Nanosecond)
	assert.Equal(t, []string{"alpha.example"}, decodePeers(t, getStub(h.Peers)))
	now = now.Add(time.Nanosecond)
	assert.Equal(t, []string{"alpha.example", "beta.example"}, decodePeers(t, getStub(h.Peers)))

	require.NoError(t, repo.Create(&model.Instance{ID: "i3", Host: "gamma.example"}))
	h.DropLocal()
	assert.Len(t, decodePeers(t, getStub(h.Peers)), 3)
}

// 捨てる前に読み始めた値を、捨てた後に積まない。
func TestTimedValue_DropDuringALoad(t *testing.T) {
	var v timedValue[int]
	got, err := v.get(time.Now, func() (int, error) {
		v.drop()
		return 1, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 1, got)
	got, err = v.get(time.Now, func() (int, error) { return 2, nil })
	require.NoError(t, err)
	assert.Equal(t, 2, got)
}
