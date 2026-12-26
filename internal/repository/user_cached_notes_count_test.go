package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elythia-network/elythia/internal/model"
)

// notesCountRepo runs during while the increment is being written.
type notesCountRepo struct {
	*remoteInvUserRepo
	reads  int
	during func()
}

func (r *notesCountRepo) FindByID(id string) (*model.User, error) {
	r.reads++
	return r.remoteInvUserRepo.FindByID(id)
}

func (r *notesCountRepo) FindByURI(uri string) (*model.User, error) {
	r.reads++
	return r.remoteInvUserRepo.FindByURI(uri)
}

func (r *notesCountRepo) IncrementNotesCount(id string, delta int, _ time.Time) error {
	u := *r.users[id]
	u.NotesCount += delta
	r.set(&u)
	if r.during != nil {
		r.during()
	}
	return nil
}

const notesCountURI = "https://r.example/u1"

func newNotesCountCache(t *testing.T) (*CachedUserRepository, *notesCountRepo) {
	t.Helper()
	inner := &notesCountRepo{remoteInvUserRepo: newRemoteInvUserRepo()}
	inner.set(&model.User{ID: "u1", URI: strPtr(notesCountURI), NotesCount: 1})
	inner.profiles["u1"] = &model.UserProfile{UserID: "u1"}
	return NewCachedUserRepositoryWithTTL(inner, time.Hour), inner
}

// リモートのノートを続けて受けても、投稿者を引き直さない (#4585)。
func TestCachedUserRepository_IncrementNotesCountKeepsTheEntries(t *testing.T) {
	c, inner := newNotesCountCache(t)
	var hooked []UserCacheInvalidation
	c.SetInvalidationHook(func(inv UserCacheInvalidation) { hooked = append(hooked, inv) })
	before, err := c.FindByURI(notesCountURI)
	require.NoError(t, err)
	_, err = c.FindProfileByUserID("u1")
	require.NoError(t, err)
	inner.profiles["u1"] = nil

	require.NoError(t, c.IncrementNotesCount("u1", 1, time.Now()))
	require.NoError(t, c.IncrementNotesCount("u1", 1, time.Now()))
	byURI, err := c.FindByURI(notesCountURI)
	require.NoError(t, err)
	byID, err := c.FindByID("u1")
	require.NoError(t, err)
	profile, err := c.FindProfileByUserID("u1")
	require.NoError(t, err)

	assert.Equal(t, []int{3, 3}, []int{byURI.NotesCount, byID.NotesCount})
	assert.NotNil(t, byURI.UpdatedAt)
	assert.NotNil(t, profile, "the write does not touch the profile")
	assert.Equal(t, 1, inner.reads)
	assert.Equal(t, 1, before.NotesCount, "a row a reader holds is not changed")
	assert.Len(t, hooked, 2, "the other processes are still told")

	require.NoError(t, c.IncrementNotesCount("u1", -1, time.Now()))
	after, err := c.FindByID("u1")
	require.NoError(t, err)
	assert.Equal(t, 2, after.NotesCount)
	assert.Equal(t, byID.UpdatedAt, after.UpdatedAt, "a decrement does not touch updatedAt")
}

// 書いている間に読まれた行は、もう足された値かもしれない。二重に足さない。
func TestCachedUserRepository_IncrementNotesCountDropsRowsReadDuringTheWrite(t *testing.T) {
	c, inner := newNotesCountCache(t)
	inner.during = func() {
		_, err := c.FindByURI(notesCountURI)
		require.NoError(t, err)
	}
	require.NoError(t, c.IncrementNotesCount("u1", 1, time.Now()))
	for _, find := range []func() (*model.User, error){
		func() (*model.User, error) { return c.FindByID("u1") },
		func() (*model.User, error) { return c.FindByURI(notesCountURI) },
	} {
		u, err := find()
		require.NoError(t, err)
		assert.Equal(t, 2, u.NotesCount)
	}
	assert.Equal(t, 1, len(c.urisByID["u1"]))
}

// 書く前に始まった読み込みは、書いた後に古い行を積まない。
func TestCachedUserRepository_IncrementNotesCountKeepsOldReadsOut(t *testing.T) {
	c, _ := newNotesCountCache(t)
	readStart := time.Now()
	require.NoError(t, c.IncrementNotesCount("u1", 1, time.Now()))
	c.storeUser("u1", &model.User{ID: "u1", NotesCount: 1}, readStart)
	u, err := c.FindByID("u1")
	require.NoError(t, err)
	assert.Equal(t, 2, u.NotesCount)
}
