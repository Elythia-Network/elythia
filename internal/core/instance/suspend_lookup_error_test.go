package instance_test

import (
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/core/instance"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingFindRepo fails FindByHost for the hosts in fail.
type failingFindRepo struct {
	*testutil.MockInstanceRepository
	fail map[string]bool
}

func (r *failingFindRepo) FindByHost(host string) (*model.Instance, error) {
	if r.fail[host] {
		return nil, errors.New("db down")
	}
	return r.MockInstanceRepository.FindByHost(host)
}

// DB を読めなかったときの「停止していない」は、その 1 回の配送にだけ使う。覚えると、
// DB が戻った後も cacheTTL の間、停止した相手へ配送を続ける。
func TestShouldSkipDelivery_LookupErrorIsNotCached(t *testing.T) {
	const bare, port = "evil.example", "evil.example:8443"
	suspended := func(host string) *model.Instance {
		return &model.Instance{ID: "i-" + host, Host: host, SuspensionState: model.SuspensionStateManuallySuspended}
	}
	for _, tc := range []struct {
		name string
		host string
		rows []string
		fail string
		// during は、読めない間の判定。
		during bool
	}{
		{name: "the host itself", host: bare, rows: []string{bare}, fail: bare},
		{name: "the row of the port", host: port, rows: []string{port}, fail: port},
		{name: "the row without the port", host: port, rows: []string{bare}, fail: bare},
		{name: "the other row decides", host: port, rows: []string{bare, port}, fail: port, during: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &failingFindRepo{MockInstanceRepository: testutil.NewMockInstanceRepository(), fail: map[string]bool{tc.fail: true}}
			for _, h := range tc.rows {
				repo.Instances[h] = suspended(h)
			}
			metaRepo := testutil.NewMockMetaRepository()
			metaRepo.Meta = &model.Meta{}
			idGen, err := id.NewGenerator("aidx")
			require.NoError(t, err)
			svc := instance.NewService(repo, metaRepo, idGen)

			require.Equal(t, tc.during, svc.ShouldSkipDelivery(tc.host))
			delete(repo.fail, tc.fail)
			assert.True(t, svc.ShouldSkipDelivery(tc.host), "the failed lookup was cached")
		})
	}
}

// 行が無いことは読めた結果なので、今までどおり覚える。
func TestShouldSkipDelivery_MissingRowIsCached(t *testing.T) {
	svc, repo, _ := newService(t)
	require.False(t, svc.ShouldSkipDelivery("new.example:8443"))
	calls := repo.FindCalls
	require.False(t, svc.ShouldSkipDelivery("new.example:8443"))
	assert.Equal(t, calls, repo.FindCalls)
	assert.Equal(t, 1, svc.SuspendCacheLen())
}
