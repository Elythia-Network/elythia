package iplog

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewService_UsesUpstreamLimits(t *testing.T) {
	s := NewService(&fakeObserver{}, &fakeMeta{}, 0)
	assert.Equal(t, 20_000, s.maxUsers)
	assert.Equal(t, 32, s.maxIPs)
}

// 利用者の数が上限に達したら、最も古く入った利用者を忘れる (本家 2026.12.0
// #18233)。忘れた利用者の同じ IP はもう一度書き、残っている利用者は抑えたまま。
func TestService_DropsOldestUserWhenFull(t *testing.T) {
	s, repo, _, _ := newTestService(t, true)
	s.maxUsers = 3

	for _, u := range []string{"u1", "u2", "u3"} {
		s.Record(u, "192.0.2.1")
	}
	require.Len(t, repo.calls(), 3)
	s.Record("u4", "192.0.2.1") // u1 を押し出す
	require.Len(t, repo.calls(), 4)
	assert.Len(t, s.seen, 3)

	s.Record("u2", "192.0.2.1")
	s.Record("u3", "192.0.2.1")
	s.Record("u4", "192.0.2.1")
	assert.Len(t, repo.calls(), 4, "users still in the set stay suppressed")

	s.Record("u1", "192.0.2.1")
	got := repo.calls()
	require.Len(t, got, 5, "the evicted user is written again")
	assert.Equal(t, "u1", got[4].userID)
	// u1 が戻ると、次に古い u2 が押し出される。
	s.Record("u2", "192.0.2.1")
	assert.Len(t, repo.calls(), 6)
}

// 1 人あたりの IP が上限に達したら、その人の最も古い IP を忘れる。
func TestService_DropsOldestIPWhenFull(t *testing.T) {
	s, repo, _, _ := newTestService(t, true)
	s.maxIPs = 3

	for i := 1; i <= 3; i++ {
		s.Record("u1", fmt.Sprintf("192.0.2.%d", i))
	}
	s.Record("u1", "192.0.2.4") // .1 を押し出す
	require.Len(t, repo.calls(), 4)
	assert.Len(t, s.seen["u1"], 3)

	s.Record("u1", "192.0.2.2")
	s.Record("u1", "192.0.2.3")
	s.Record("u1", "192.0.2.4")
	assert.Len(t, repo.calls(), 4)

	s.Record("u1", "192.0.2.1")
	assert.Len(t, repo.calls(), 5, "the evicted IP is written again")
	// 他の利用者の枠は別。
	s.Record("u2", "192.0.2.1")
	assert.Len(t, repo.calls(), 6)
}

// 窓が切り替わると、利用者の並びも空に戻る。古い並びが残ると、新しい窓で
// 入っていない利用者を数えて早く押し出す。
func TestService_WindowResetClearsUserOrder(t *testing.T) {
	s, repo, _, clock := newTestService(t, true)
	s.maxUsers = 2

	s.Record("u1", "192.0.2.1")
	s.Record("u2", "192.0.2.1")
	*clock = clock.Add(s.window)
	s.Record("u3", "192.0.2.1")
	s.Record("u4", "192.0.2.1")
	assert.Len(t, s.users, 2)
	s.Record("u3", "192.0.2.1")
	s.Record("u4", "192.0.2.1")
	assert.Len(t, repo.calls(), 4)
}

// 書き込みに失敗して印を外した IP は、上限の数にも入らない。
func TestService_UnmarkFreesTheSlot(t *testing.T) {
	s, repo, _, _ := newTestService(t, true)
	s.maxIPs = 2
	repo.fail = 1

	s.Record("u1", "192.0.2.1") // 失敗して印を外す
	s.Record("u1", "192.0.2.2")
	s.Record("u1", "192.0.2.3")
	assert.Len(t, repo.calls(), 2)
	assert.Equal(t, []string{"192.0.2.2", "192.0.2.3"}, s.seen["u1"])
}
