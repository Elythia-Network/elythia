package signup_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/core/signup"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// 途中で失敗した登録は、利用者の行を残さない。残ると、鍵やプロフィールの無い
// 利用者がその名前を塞いで、登録し直せなくなる。
func TestSignup_FailureLeavesNothing(t *testing.T) {
	db := integrationDB(t)
	const prefix = "itsgtx_"
	cleanupSignupRows(t, db, prefix)
	t.Cleanup(func() { cleanupSignupRows(t, db, prefix) })
	svc := newTxService(t, db)
	hook := &countingCreatedHook{}
	svc.SetWebhookHook(hook)

	// 利用者とプロフィールを書いた後の INSERT を失敗させる。
	used := &model.UsedUsername{Username: prefix + "alice"}
	require.NoError(t, db.Create(used).Error)
	_, err := svc.Signup(prefix+"Alice", "hunter22", false, signup.UsernamePolicyPublic)
	require.Error(t, err)
	var users int64
	require.NoError(t, db.Model(&model.User{}).Where(`"usernameLower" = ?`, prefix+"alice").Count(&users).Error)
	assert.Zero(t, users)
	assert.Zero(t, atomic.LoadInt32(&hook.n), "失敗したときは webhook を出さない")

	require.NoError(t, db.Where("username = ?", used.Username).Delete(&model.UsedUsername{}).Error)
	_, err = svc.Signup(prefix+"Alice", "hunter22", false, signup.UsernamePolicyPublic)
	require.NoError(t, err, "同じ名前で登録し直せる")
	assert.Equal(t, int32(1), atomic.LoadInt32(&hook.n))
}

// 名前の確認と INSERT の間に同じ名前の登録が commit したときも、内部エラーではなく
// 重複として返す。
func TestSignup_ConcurrentSameUsernameIsDuplicate(t *testing.T) {
	db := integrationDB(t)
	const prefix = "itsgrc_"
	cleanupSignupRows(t, db, prefix)
	t.Cleanup(func() { cleanupSignupRows(t, db, prefix) })
	svc := newTxService(t, db)

	token := "itsgrctoken00016"
	rival := db.Begin()
	require.NoError(t, rival.Error)
	defer rival.Rollback()
	require.NoError(t, rival.Create(&model.User{ID: prefix + "rival", Username: prefix + "bob", UsernameLower: prefix + "bob", Token: &token}).Error)
	var pid int
	require.NoError(t, rival.Raw("SELECT pg_backend_pid()").Scan(&pid).Error)

	result := make(chan error, 1)
	go func() {
		_, err := svc.Signup(prefix+"bob", "hunter22", false, signup.UsernamePolicyPublic)
		result <- err
	}()
	// 登録の INSERT が、相手の commit を待つところまで進むのを待つ。
	require.Eventually(t, func() bool {
		var blocked int64
		err := db.Raw("SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))", pid).Scan(&blocked).Error
		return err == nil && blocked > 0
	}, 10*time.Second, 5*time.Millisecond)
	require.NoError(t, rival.Commit().Error)
	assert.ErrorIs(t, <-result, signup.ErrUsernameAlreadyExists)
}

// トランザクションで作っても、行の中身は以前と同じ (root の印、ホスト、鍵)。
func TestSignup_TxStoresRootHostAndKeys(t *testing.T) {
	db := integrationDB(t)
	const prefix = "itsgrw_"
	cleanupSignupRows(t, db, prefix)
	t.Cleanup(func() { cleanupSignupRows(t, db, prefix) })
	svc := newTxService(t, db)
	svc.SetKeypairRepo(repository.NewUserKeypairRepository(db))
	load := func(db *gorm.DB, id string) (u model.User, p model.UserProfile) {
		require.NoError(t, db.First(&u, "id = ?", id).Error)
		require.NoError(t, db.First(&p, `"userId" = ?`, id).Error)
		return u, p
	}

	root, err := svc.Signup(prefix+"root", "hunter22", true, signup.UsernamePolicyPublic)
	require.NoError(t, err)
	u, p := load(db, root.User.ID)
	assert.True(t, u.IsRoot)
	assert.Nil(t, u.Host)
	assert.NotNil(t, u.FederationEnabledAt)
	require.NotNil(t, u.Token)
	assert.Equal(t, root.Token, *u.Token)
	assert.NotNil(t, p.Password)
	var keys int64
	require.NoError(t, db.Model(&model.UserKeypair{}).Where(`"userId" = ?`, u.ID).Count(&keys).Error)
	assert.Equal(t, int64(1), keys)

	host := "remote.example"
	remote, err := svc.SignupWithHost(prefix+"remote", "hunter22", false, &host, signup.UsernamePolicyPublic)
	require.NoError(t, err)
	u, _ = load(db, remote.User.ID)
	assert.False(t, u.IsRoot)
	require.NotNil(t, u.Host)
	assert.Equal(t, host, *u.Host)
	assert.Nil(t, u.FederationEnabledAt)
}
