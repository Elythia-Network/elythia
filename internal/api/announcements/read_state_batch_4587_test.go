package announcements_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/api/announcements"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// readCountingRepo counts the lookups of the read state.
type readCountingRepo struct {
	*testutil.MockAnnouncementRepository
	calls int
	err   error
}

func (r *readCountingRepo) IsRead(userID, id string) (bool, error) {
	r.calls++
	return r.MockAnnouncementRepository.IsRead(userID, id)
}

func (r *readCountingRepo) ListReadIDs(userID string, ids []string) ([]string, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.MockAnnouncementRepository.ListReadIDs(userID, ids)
}

func listAnnouncements(t *testing.T, repo *readCountingRepo, n int) []map[string]any {
	t.Helper()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	for i := range n {
		aid := fmt.Sprintf("a%03d", i)
		repo.Items[aid] = &model.Announcement{ID: aid, Title: aid, Text: "t", IsActive: true}
		// 2件に1件を既読にする。
		if i%2 == 0 {
			require.NoError(t, repo.MarkRead(&model.AnnouncementRead{UserID: "u1", AnnouncementID: aid}))
		}
	}
	h := announcements.NewHandler(repo, idGen, nil)
	rec := doPost(h.List, `{"limit":100}`, &model.User{ID: "u1"})
	require.Equal(t, http.StatusOK, rec.Code)
	var out []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Len(t, out, n)
	return out
}

// 既読は行ごとでなく、ページで1回だけ引く。
func TestList_ReadStateLookupsDoNotGrowWithRows(t *testing.T) {
	for _, n := range []int{2, 20} {
		repo := &readCountingRepo{MockAnnouncementRepository: testutil.NewMockAnnouncementRepository()}
		for _, a := range listAnnouncements(t, repo, n) {
			aid := a["id"].(string)
			assert.Equal(t, repo.Reads["u1:"+aid], a["isRead"], aid)
		}
		assert.Equal(t, 1, repo.calls, "%d件", n)
	}
}

func TestList_ReadStateFailureKeepsTheList(t *testing.T) {
	repo := &readCountingRepo{MockAnnouncementRepository: testutil.NewMockAnnouncementRepository(), err: errors.New("db down")}
	for _, a := range listAnnouncements(t, repo, 3) {
		assert.Equal(t, false, a["isRead"])
	}
}
