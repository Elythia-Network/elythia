package notesfilter_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	corenote "github.com/elythia-network/elythia/internal/core/note"
	"github.com/elythia-network/elythia/internal/core/notesfilter"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingFollows counts the follow lookups of a visibility filter.
type countingFollows struct {
	*testutil.MockFollowingRepository
	calls int
	err   error
}

func (c *countingFollows) Exists(a, b string) (bool, error) {
	c.calls++
	if c.err != nil {
		return false, c.err
	}
	return c.MockFollowingRepository.Exists(a, b)
}

func (c *countingFollows) FilterFollowingsFromAnchor(anchor string, ids []string) ([]string, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	return c.MockFollowingRepository.FilterFollowingsFromAnchor(anchor, ids)
}

// visibilityFixture builds n rounds of notes covering every branch of
// CanSeeNote. Half of the authors are followed by "me".
func visibilityFixture(n int) ([]*model.Note, *countingFollows) {
	follows := &countingFollows{MockFollowingRepository: testutil.NewMockFollowingRepository()}
	me := "me"
	var notes []*model.Note
	for i := range n {
		author := fmt.Sprintf("author%d", i)
		if i%2 == 0 {
			follows.Followings[author] = &model.Following{ID: author, FollowerID: me, FolloweeID: author}
		}
		add := func(kind string, note model.Note) {
			note.ID = fmt.Sprintf("%s%d", kind, i)
			if note.UserID == "" {
				note.UserID = author
			}
			notes = append(notes, &note)
		}
		add("public", model.Note{Visibility: model.NoteVisibilityPublic})
		add("home", model.Note{Visibility: model.NoteVisibilityHome})
		add("followers", model.Note{Visibility: model.NoteVisibilityFollowers})
		add("followersAgain", model.Note{Visibility: model.NoteVisibilityFollowers})
		add("mine", model.Note{Visibility: model.NoteVisibilityFollowers, UserID: me})
		add("replyToMe", model.Note{Visibility: model.NoteVisibilityFollowers, ReplyUserID: &me})
		add("mention", model.Note{Visibility: model.NoteVisibilityFollowers, Mentions: model.StringArray{me}})
		add("specified", model.Note{Visibility: model.NoteVisibilitySpecified, VisibleUserIDs: model.StringArray{me}})
		add("specifiedToOthers", model.Note{Visibility: model.NoteVisibilitySpecified, VisibleUserIDs: model.StringArray{"x"}})
	}
	return append(notes, nil), follows
}

func noteIDsOf(notes []*model.Note) []string {
	ids := make([]string, 0, len(notes))
	for _, n := range notes {
		ids = append(ids, n.ID)
	}
	return ids
}

// 1件ずつCanSeeNoteを呼んだときと同じノートが同じ順で残り、フォローを引く回数は
// 件数によらず1回。
func TestFilterVisible_OneFollowLookupPerList(t *testing.T) {
	for _, viewer := range []*model.User{nil, {ID: "me"}} {
		for _, n := range []int{1, 12} {
			notes, follows := visibilityFixture(n)
			want := []*model.Note{}
			for _, note := range notes {
				if corenote.CanSeeNote(viewer, note, follows) {
					want = append(want, note)
				}
			}
			for name, filter := range map[string]func() []*model.Note{
				"notesfilter":  func() []*model.Note { return notesfilter.FilterVisible(viewer, notes, follows) },
				"QueryService": func() []*model.Note { return corenote.NewQueryService(nil, follows).FilterVisible(viewer, notes) },
			} {
				follows.calls = 0
				assert.Equal(t, want, filter(), name)
				wantCalls := 1
				if viewer == nil {
					wantCalls = 0
				}
				assert.Equal(t, wantCalls, follows.calls, "%s n=%d", name, n)
			}
		}
	}
}

// フォローを引けないときと、引く先が無いときは、フォロワー限定のノートを見せない。
func TestFilterVisible_UnknownFollowsStayHidden(t *testing.T) {
	notes, follows := visibilityFixture(1)
	follows.err = errors.New("db down")
	want := []string{"public0", "home0", "mine0", "replyToMe0", "mention0", "specified0"}
	for _, repo := range []repository.FollowingRepository{follows, nil} {
		assert.Equal(t, want, noteIDsOf(notesfilter.FilterVisible(&model.User{ID: "me"}, notes, repo)))
	}
	// フォローを聞く必要の無い一覧では引かない。
	follows.calls = 0
	notesfilter.FilterVisible(&model.User{ID: "me"}, notes[:2], follows)
	assert.Zero(t, follows.calls)
}
