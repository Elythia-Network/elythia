package antenna

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingUserListRepo counts the list lookups matchSource performs for the
// `list` source.
type countingUserListRepo struct {
	*testutil.MockUserListRepository
	findCalls    int
	membersCalls int
}

func (c *countingUserListRepo) FindByID(id string) (*model.UserList, error) {
	c.findCalls++
	return c.MockUserListRepository.FindByID(id)
}

func (c *countingUserListRepo) ListMembers(listID string) ([]*model.UserListMembership, error) {
	c.membersCalls++
	return c.MockUserListRepository.ListMembers(listID)
}

// homeAndListFixture wires counting repos and registers one `home` and one
// `list` antenna that both listen for "elythia". owner follows author and
// author is in owner's list, so only the keyword decides the match.
func homeAndListFixture(t *testing.T) (*Service, *countingFollowingRepo, *countingUserListRepo) {
	t.Helper()
	svc, repo := newSvc(t)
	follows := newCountingFollowingRepo()
	require.NoError(t, follows.Create(&model.Following{ID: "f1", FollowerID: "owner", FolloweeID: "author"}))
	svc.SetFollowingRepo(follows)
	lists := &countingUserListRepo{MockUserListRepository: testutil.NewMockUserListRepository()}
	listID := "ul-4521"
	require.NoError(t, lists.Create(&model.UserList{ID: listID, UserID: "owner", Name: "team"}))
	require.NoError(t, lists.AddMember(&model.UserListMembership{UserListID: listID, UserID: "author"}))
	svc.SetUserListRepo(lists)

	repo.Antennas["ant-home"] = makeAntenna(t, "ant-home", "owner", [][]string{{"elythia"}}, func(a *model.Antenna) {
		a.Src = model.AntennaSourceHome
	})
	repo.Antennas["ant-list"] = makeAntenna(t, "ant-list", "owner", [][]string{{"elythia"}}, func(a *model.Antenna) {
		a.Src = model.AntennaSourceList
		a.UserListID = &listID
	})
	return svc, follows, lists
}

// #4521: a note that misses the keywords must not cost any DB read for the
// `home` / `list` sources or for the followers visibility gate.
func TestOnNoteCreated_KeywordMissSkipsDBReads(t *testing.T) {
	for _, vis := range []model.NoteVisibility{model.NoteVisibilityPublic, model.NoteVisibilityFollowers} {
		t.Run(string(vis), func(t *testing.T) {
			svc, follows, lists := homeAndListFixture(t)
			text := "nothing interesting"
			svc.OnNoteCreated(
				&model.Note{ID: "n-miss", UserID: "author", Text: &text, Visibility: vis},
				&model.User{ID: "author", Username: "author"},
			)
			assert.Zero(t, follows.existsCalls, "keyword miss must not query follows")
			assert.Zero(t, lists.findCalls, "keyword miss must not look up the list")
			assert.Zero(t, lists.membersCalls, "keyword miss must not load list members")
			for _, id := range []string{"ant-home", "ant-list"} {
				rows, err := svc.Notes(context.Background(), "owner", id, 100, "", "")
				require.NoError(t, err)
				assert.Empty(t, rows, id)
			}
		})
	}
}

// The control: a keyword hit still reaches the source checks and is delivered
// to both antennas, so the reorder did not drop the source evaluation.
func TestOnNoteCreated_KeywordHitStillChecksSource(t *testing.T) {
	svc, follows, lists := homeAndListFixture(t)
	text := "hello elythia"
	svc.OnNoteCreated(
		&model.Note{ID: "n-hit", UserID: "author", Text: &text, Visibility: model.NoteVisibilityPublic},
		&model.User{ID: "author", Username: "author"},
	)
	assert.Equal(t, 1, follows.existsCalls)
	assert.Equal(t, 1, lists.findCalls)
	assert.Equal(t, 1, lists.membersCalls)
	for _, id := range []string{"ant-home", "ant-list"} {
		rows, err := svc.Notes(context.Background(), "owner", id, 100, "", "")
		require.NoError(t, err)
		assert.Equal(t, []string{"n-hit"}, rows, id)
	}

	// 受信元の判定が残っていること: フォローしていない・リストにいない人の
	// ノートは、キーワードが合っても載らない。
	svc.OnNoteCreated(
		&model.Note{ID: "n-stranger", UserID: "stranger", Text: &text, Visibility: model.NoteVisibilityPublic},
		&model.User{ID: "stranger", Username: "stranger"},
	)
	for _, id := range []string{"ant-home", "ant-list"} {
		rows, err := svc.Notes(context.Background(), "owner", id, 100, "", "")
		require.NoError(t, err)
		assert.Equal(t, []string{"n-hit"}, rows, id)
	}
}

// #4521: the exclude keywords are also checked before the DB-backed checks. An
// antenna with only exclude keywords drops a note that has the excluded word
// without reading follows or lists.
func TestOnNoteCreated_ExcludeKeywordHitSkipsDBReads(t *testing.T) {
	svc, follows, lists := homeAndListFixture(t)
	for _, id := range []string{"ant-home", "ant-list"} {
		a := svc.repo.(*testutil.MockAntennaRepository).Antennas[id]
		a.Keywords = []byte("[]")
		a.ExcludeKeywords = []byte(`[["elythia"]]`)
	}
	text := "hello elythia"
	svc.OnNoteCreated(
		&model.Note{ID: "n-excluded", UserID: "author", Text: &text, Visibility: model.NoteVisibilityFollowers},
		&model.User{ID: "author", Username: "author"},
	)
	assert.Zero(t, follows.existsCalls, "excluded note must not query follows")
	assert.Zero(t, lists.findCalls, "excluded note must not look up the list")
	assert.Zero(t, lists.membersCalls, "excluded note must not load list members")
	for _, id := range []string{"ant-home", "ant-list"} {
		rows, err := svc.Notes(context.Background(), "owner", id, 100, "", "")
		require.NoError(t, err)
		assert.Empty(t, rows, id)
	}
}
