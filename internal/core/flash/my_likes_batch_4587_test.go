package flash

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// countingFlashRepo counts the flash reads. FindByIDs answers in reverse, as
// SQL promises no order.
type countingFlashRepo struct {
	*testutil.MockFlashRepository
	calls int
	err   error
}

func (r *countingFlashRepo) FindByID(id string) (*model.Flash, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.MockFlashRepository.FindByID(id)
}

func (r *countingFlashRepo) FindByIDs(ids []string) ([]*model.Flash, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	rows, err := r.MockFlashRepository.FindByIDs(ids)
	slices.Reverse(rows)
	return rows, err
}

// orderedFlashLikes lists fixed likes.
type orderedFlashLikes struct {
	*testutil.MockFlashLikeRepository
	rows []*model.FlashLike
}

func (r orderedFlashLikes) ListByUserSearch(_, _, _, _ string, _, _ int) ([]*model.FlashLike, error) {
	return r.rows, nil
}

// いいねしたPlayの一覧は、件数によらずPlayを1回で引き、いいねの順のまま返す。
// 消えたものと非公開になったものは飛ばす (#4587)。
func TestMyLikes_ReadsFlashesOnce(t *testing.T) {
	setup := func(n int) (*Service, *countingFlashRepo, []string) {
		repo := &countingFlashRepo{MockFlashRepository: testutil.NewMockFlashRepository()}
		likes := orderedFlashLikes{MockFlashLikeRepository: testutil.NewMockFlashLikeRepository()}
		want := []string{}
		add := func(flashID string) {
			likes.rows = append(likes.rows, &model.FlashLike{ID: "l-" + flashID, UserID: "liker", FlashID: flashID})
		}
		for i := range n {
			pub, priv := fmt.Sprintf("p%02d", (i*7)%n), fmt.Sprintf("s%02d", i)
			repo.Flashes[pub] = &model.Flash{ID: pub, UserID: "owner", Visibility: "public"}
			repo.Flashes[priv] = &model.Flash{ID: priv, UserID: "owner", Visibility: "private"}
			add(pub)
			add(priv)
			add("gone" + pub)
			want = append(want, "l-"+pub+"/"+pub)
		}
		idGen, err := id.NewGenerator("aidx")
		require.NoError(t, err)
		return NewService(repo, likes, idGen), repo, want
	}
	for _, n := range []int{0, 2, 15} {
		svc, repo, want := setup(n)
		rows, err := svc.MyLikes("liker", "", "", "", 100, 0)
		require.NoError(t, err)
		got := []string{}
		for _, r := range rows {
			got = append(got, r.LikeID+"/"+r.Flash.ID)
		}
		assert.Equal(t, want, got)
		assert.Equal(t, 1, repo.calls, "%d件", n)
	}

	// 障害を、いいねが無いことと区別できるようにする。
	svc, repo, _ := setup(2)
	repo.err = errors.New("db down")
	_, err := svc.MyLikes("liker", "", "", "", 100, 0)
	assert.ErrorIs(t, err, repo.err)
}
