package repository

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserRepository_FindProfileByVerifyCode(t *testing.T) {
	repo := NewUserRepository(testDB)
	u := insertTestUser(t, "verify_u1", "vu1")
	defer cleanupUser(t, u.ID)

	// profile 作成
	require.NoError(t, repo.CreateProfile(&model.UserProfile{UserID: u.ID}))

	code := "test-verify-code-123"
	require.NoError(t, repo.UpdateProfile(u.ID, map[string]any{"emailVerifyCode": code}))

	got, err := repo.FindProfileByVerifyCode(code)
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.UserID)
}

func TestUserRepository_FindProfileByVerifyCode_NotFound(t *testing.T) {
	repo := NewUserRepository(testDB)
	_, err := repo.FindProfileByVerifyCode("nonexistent-code")
	assert.Error(t, err)
}

// 確認メールを送った後に別の人が同じアドレスを確認済みにしたら、確認済みにしない。
func TestUserRepository_ConfirmEmail(t *testing.T) {
	repo := NewUserRepository(testDB)
	const email = "confirm@it.example"
	seed := func(id string) {
		u := insertTestUser(t, id, id)
		t.Cleanup(func() { cleanupUser(t, u.ID) })
		require.NoError(t, repo.CreateProfile(&model.UserProfile{UserID: u.ID}))
		require.NoError(t, repo.UpdateProfile(u.ID, map[string]any{"email": email, "emailVerifyCode": "code-" + id}))
	}
	const n = 6
	for i := range n {
		seed(fmt.Sprintf("confirm%d", i))
	}
	require.ErrorIs(t, repo.ConfirmEmail("confirm0", "other"), ErrNotFound)
	require.ErrorIs(t, repo.ConfirmEmail("confirm0", "a\x00"), ErrNotFound)

	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			id := fmt.Sprintf("confirm%d", i)
			errs[i] = repo.ConfirmEmail(id, "code-"+id)
		})
	}
	wg.Wait()
	ok := 0
	for i, err := range errs {
		p, ferr := repo.FindProfileByUserID(fmt.Sprintf("confirm%d", i))
		require.NoError(t, ferr)
		assert.Equal(t, err == nil, p.EmailVerified)
		assert.Equal(t, err == nil, p.EmailVerifyCode == nil)
		if err == nil {
			ok++
			continue
		}
		require.ErrorIs(t, err, ErrEmailInUse)
	}
	assert.Equal(t, 1, ok, "only one account may confirm the address")
}

// 数えてから確認済みにするまでを、同じアドレスどうしで直列にする。
func TestLockVerifiedEmail_Serializes(t *testing.T) {
	first := testDB.Begin()
	require.NoError(t, first.Error)
	defer first.Rollback()
	_, err := LockVerifiedEmail(first, "lock@it.example", "")
	require.NoError(t, err)

	second := testDB.Begin()
	require.NoError(t, second.Error)
	defer second.Rollback()
	require.NoError(t, second.Exec(`SET LOCAL lock_timeout = '200ms'`).Error)
	_, err = LockVerifiedEmail(second, "lock@it.example", "")
	require.Error(t, err, "the same address must wait")
}

// ConfirmEmail は同じアドレスの確認が終わるのを待つ。待つ間にアドレスを変えていたら、
// 新しいアドレスを確認済みにしない。
func TestUserRepository_ConfirmEmailWaitsAndRechecksTheCode(t *testing.T) {
	repo := NewUserRepository(testDB)
	u := insertTestUser(t, "confirmwait", "confirmwait")
	t.Cleanup(func() { cleanupUser(t, u.ID) })
	require.NoError(t, repo.CreateProfile(&model.UserProfile{UserID: u.ID}))
	require.NoError(t, repo.UpdateProfile(u.ID, map[string]any{"email": "old@it.example", "emailVerifyCode": "old"}))

	tx := testDB.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	_, err := LockVerifiedEmail(tx, "old@it.example", "")
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- repo.ConfirmEmail(u.ID, "old") }()
	select {
	case err := <-done:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, repo.UpdateProfile(u.ID, map[string]any{"email": "new@it.example", "emailVerifyCode": "new"}))
	require.NoError(t, tx.Commit().Error)
	require.ErrorIs(t, <-done, ErrNotFound)
	p, err := repo.FindProfileByUserID(u.ID)
	require.NoError(t, err)
	assert.False(t, p.EmailVerified)
}
