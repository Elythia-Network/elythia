package ap

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

type countingFetcher struct {
	mockFetcher
	calls int
}

func (f *countingFetcher) FetchObject(uri string) ([]byte, error) {
	f.calls++
	return f.mockFetcher.FetchObject(uri)
}

// 取り込み済みのリモートの利用者は、文書を取りに行かずに返す (#4585)。
func TestAPIShow_KnownRemoteUserIsNotFetched(t *testing.T) {
	const body = `{"uri":"https://remote.example/users/alice"}`
	host, uri := "remote.example", "https://remote.example/users/alice"
	alice := &model.User{ID: "ru1", Username: "remote_alice", Host: &host, URI: &uri}
	person := mockFetcher{data: []byte(`{"type":"Person","id":"` + uri + `"}`)}

	h, users, _, _ := newHandler(t)
	fetcher := &countingFetcher{mockFetcher: person}
	h.SetRemote(fetcher, &mockResolver{user: alice})
	rec := postJSON(h.APIShow, body)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 1, fetcher.calls, "an unknown user is fetched")

	users.Users["ru1"] = alice
	rec = postJSON(h.APIShow, body)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"type":"User"`)
	assert.Contains(t, rec.Body.String(), "remote_alice")
	assert.Equal(t, 1, fetcher.calls)

	// 引けないときに「知らない」として取りに行かない (#4517)。
	users.FindByURIErr = assert.AnError
	rec = postJSON(h.APIShow, body)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, 1, fetcher.calls)
}
