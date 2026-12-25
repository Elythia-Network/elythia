package ephemeral_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/core/ephemeral"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/elythia-network/elythia/internal/testutil"
)

// dbActor creates the actor row in the database the way the resolver does:
// from its own fetch, not from the value in Redis. isLocked marks such a row.
type dbActor struct {
	users repository.UserRepository
	fail  string // the ID whose fetch fails
}

func (a dbActor) MaterializeActor(uri, preassignedID string) (*model.User, error) {
	if preassignedID == a.fail {
		return nil, errors.New("fetch failed")
	}
	if u, err := a.users.FindByID(preassignedID); err == nil {
		return u, nil
	}
	host := "remote.example"
	u := &model.User{ID: preassignedID, Username: preassignedID, UsernameLower: preassignedID, Host: &host, URI: &uri, IsLocked: true}
	return u, a.users.Create(u)
}

// 引用ノートを DB に起こすとき、引用先とその著者も Redis の値のままではなく、同じ
// 手順で起こす。GORM は関連を付けたまま Create すると一緒に INSERT するので、実 DB
// で確かめる。
func TestMaterializer_EnsureNote_QuotedNote(t *testing.T) {
	db := testutil.MustOpenTestDB()
	testutil.ApplyMigrations(db)
	users, notes := repository.NewUserRepository(db), repository.NewNoteRepository(db)
	ctx := context.Background()
	ids := []string{"eqn1", "eqn2", "eqn3"}
	userOf := map[string]string{"eqn1": "equ1", "eqn2": "equ2", "eqn3": "equ3"}

	// eqn1 が eqn2 を、eqn2 が eqn3 を引用する。すべて Redis にだけある。
	setup := func(t *testing.T, failActor string) (*ephemeral.Materializer, *ephemeral.Store) {
		clean := func() {
			db.Exec(`DELETE FROM "note" WHERE id IN ?`, ids)
			db.Exec(`DELETE FROM "user" WHERE id IN ?`, []string{"equ1", "equ2", "equ3"})
		}
		clean()
		t.Cleanup(clean)
		s := newStore(t, time.Minute)
		for i, id := range ids {
			n := sampleNote(id, "https://remote.example/notes/"+id, userOf[id])
			if i+1 < len(ids) {
				n.RenoteID = &ids[i+1]
			}
			require.NoError(t, s.PutNote(ctx, n, sampleUser(userOf[id], "https://remote.example/users/"+userOf[id])))
		}
		return ephemeral.NewMaterializer(s, notes, dbActor{users: users, fail: failActor}), s
	}
	rows := func(t *testing.T) (noteIDs, userIDs []string) {
		t.Helper()
		require.NoError(t, db.Model(&model.Note{}).Where("id IN ?", ids).Order("id").Pluck("id", &noteIDs).Error)
		require.NoError(t, db.Model(&model.User{}).Where(`id LIKE 'equ_' AND "isLocked"`).Order("id").Pluck("id", &userIDs).Error)
		var fromRedis int64
		require.NoError(t, db.Model(&model.User{}).Where(`id LIKE 'equ_' AND NOT "isLocked"`).Count(&fromRedis).Error)
		assert.Zero(t, fromRedis, "an author row was inserted from the value in Redis")
		return noteIDs, userIDs
	}

	t.Run("the quoted note goes through the same steps", func(t *testing.T) {
		m, s := setup(t, "")
		got, err := m.EnsureNote(ctx, "eqn1")
		require.NoError(t, err)
		require.NotNil(t, got.Renote)
		assert.Equal(t, "eqn2", got.Renote.ID)
		noteIDs, userIDs := rows(t)
		assert.Equal(t, []string{"eqn1", "eqn2"}, noteIDs, "only one level is followed")
		assert.Equal(t, []string{"equ1", "equ2"}, userIDs)
		left, err := s.GetNotes(ctx, []string{"eqn1", "eqn2"})
		require.NoError(t, err)
		assert.Empty(t, left, "the promoted notes must leave Redis")
	})

	t.Run("the quoted note cannot be promoted", func(t *testing.T) {
		m, _ := setup(t, "equ2")
		got, err := m.EnsureNote(ctx, "eqn1")
		require.NoError(t, err)
		require.NotNil(t, got.RenoteID)
		noteIDs, userIDs := rows(t)
		assert.Equal(t, []string{"eqn1"}, noteIDs)
		assert.Equal(t, []string{"equ1"}, userIDs)
	})
}
