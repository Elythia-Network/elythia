package note_test

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingChainRepo counts the note reads. vanish is a note that is gone by
// the time the notes themselves are read.
type countingChainRepo struct {
	*testutil.MockNoteRepository
	calls    int
	vanish   string
	chainErr error
	notesErr error
}

func (r *countingChainRepo) FindByIDWithRelations(id string) (*model.Note, error) {
	r.calls++
	return r.MockNoteRepository.FindByIDWithRelations(id)
}

func (r *countingChainRepo) ListReplyChainIDs(id string, limit int) ([]string, error) {
	r.calls++
	if r.chainErr != nil {
		return nil, r.chainErr
	}
	return r.MockNoteRepository.ListReplyChainIDs(id, limit)
}

func (r *countingChainRepo) FindManyByIDsWithUser(ids []string) ([]*model.Note, error) {
	r.calls++
	if r.notesErr != nil {
		return nil, r.notesErr
	}
	delete(r.Notes, r.vanish)
	return r.MockNoteRepository.FindManyByIDsWithUser(ids)
}

// newChain builds n00 <- n01 <- ... and returns a service over it.
func newChain(n int) (*note.QueryService, *countingChainRepo) {
	repo := &countingChainRepo{MockNoteRepository: testutil.NewMockNoteRepository()}
	for i := range n {
		row := &model.Note{ID: fmt.Sprintf("n%02d", i), UserID: "a", Visibility: model.NoteVisibilityPublic}
		if i > 0 {
			parent := fmt.Sprintf("n%02d", i-1)
			row.ReplyID = &parent
		}
		repo.Notes[row.ID] = row
	}
	return note.NewQueryService(repo, nil), repo
}

func conversationIDs(t *testing.T, svc *note.QueryService, id string, limit, offset int) []string {
	t.Helper()
	rows, err := svc.Conversation(nil, id, limit, offset)
	require.NoError(t, err)
	out := []string{}
	for _, n := range rows {
		out = append(out, n.ID)
	}
	return out
}

// 会話の祖先は、深さによらず同じ回数の読み取りで引く (#4587)。
func TestQueryService_Conversation_ReadsDoNotGrowWithDepth(t *testing.T) {
	count := func(depth int) int {
		svc, repo := newChain(depth + 1)
		got := conversationIDs(t, svc, fmt.Sprintf("n%02d", depth), 100, 0)
		require.Len(t, got, depth)
		for i, id := range got {
			require.Equal(t, fmt.Sprintf("n%02d", depth-1-i), id, "近い順")
		}
		return repo.calls
	}
	assert.Equal(t, count(2), count(40))
}

func TestQueryService_Conversation_EdgesOfTheChain(t *testing.T) {
	svc, repo := newChain(6)
	assert.Equal(t, []string{"n03", "n02"}, conversationIDs(t, svc, "n05", 2, 1))
	assert.Equal(t, []string{"n00"}, conversationIDs(t, svc, "n05", 2, 4))
	assert.Empty(t, conversationIDs(t, svc, "n05", 2, 5))
	assert.Empty(t, conversationIDs(t, svc, "n05", 2, math.MaxInt))

	// 起点に戻る輪でも、起点は返さない。
	last := "n05"
	repo.Notes["n00"].ReplyID = &last
	assert.Equal(t, []string{"n04", "n03", "n02", "n01", "n00"}, conversationIDs(t, svc, "n05", 100, 0))

	// 読む間に消えたノートがあれば、その手前まで返す。
	repo.vanish = "n02"
	assert.Equal(t, []string{"n04", "n03"}, conversationIDs(t, svc, "n05", 100, 0))
}

// DBの障害を、祖先が無いことと区別できるようにする。
func TestQueryService_Conversation_DBFailureIsAnError(t *testing.T) {
	down := errors.New("db down")
	svc, repo := newChain(3)
	repo.chainErr = down
	_, err := svc.Conversation(nil, "n02", 10, 0)
	require.ErrorIs(t, err, down)

	svc, repo = newChain(3)
	repo.notesErr = down
	_, err = svc.Conversation(nil, "n02", 10, 0)
	require.ErrorIs(t, err, down)
}
