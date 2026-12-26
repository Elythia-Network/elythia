package repository

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingInstances counts FindManyByHosts on a real repository. onRead runs
// after the rows were read and before they are returned.
type countingInstances struct {
	InstanceRepository
	calls  atomic.Int64
	hosts  atomic.Int64
	err    error
	onRead func()
}

func (c *countingInstances) FindManyByHosts(hosts []string) ([]*model.Instance, error) {
	c.calls.Add(1)
	c.hosts.Add(int64(len(hosts)))
	if c.err != nil {
		return nil, c.err
	}
	rows, err := c.InstanceRepository.FindManyByHosts(hosts)
	if c.onRead != nil {
		c.onRead()
	}
	return rows, err
}

type instanceInfoFixture struct {
	inner *countingInstances
	cache *CachedInstanceRepository
	now   time.Time
}

func newInstanceInfoFixture(t *testing.T, maxHosts int, hosts ...string) *instanceInfoFixture {
	t.Helper()
	f := &instanceInfoFixture{inner: &countingInstances{InstanceRepository: NewInstanceRepository(testDB)}, now: time.Now()}
	f.cache = newCachedInstanceRepository(f.inner, time.Minute, maxHosts, func() time.Time { return f.now })
	for i, h := range hosts {
		inst := newTestInstance(fmt.Sprintf("i_info_%d", i), h)
		inst.Name = new("name of " + h)
		inst.SoftwareName = new("misskey")
		inst.SoftwareVersion = new("1.0.0")
		inst.IconURL = new("https://" + h + "/icon.png")
		inst.FaviconURL = new("https://" + h + "/favicon.png")
		inst.ThemeColor = new("#112233")
		inst.Description = new("not shown")
		require.NoError(t, f.inner.Create(inst))
		t.Cleanup(func() { cleanupInstance(t, inst.ID) })
	}
	return f
}

// info returns host → row and fails the test on an error.
func (f *instanceInfoFixture) info(t *testing.T, hosts ...string) map[string]*model.Instance {
	t.Helper()
	rows, err := f.cache.FindInfoByHosts(hosts)
	require.NoError(t, err)
	out := map[string]*model.Instance{}
	for _, r := range rows {
		out[r.Host] = r
	}
	return out
}

func TestCachedInstanceRepository_FindInfoByHosts(t *testing.T) {
	f := newInstanceInfoFixture(t, 100, "info-a.example", "info-b.example")

	got := f.info(t, "info-a.example", "info-none.example")
	require.Len(t, got, 1)
	assert.Equal(t, &model.Instance{
		Host: "info-a.example", Name: new("name of info-a.example"), SoftwareName: new("misskey"), SoftwareVersion: new("1.0.0"),
		IconURL: new("https://info-a.example/icon.png"), FaviconURL: new("https://info-a.example/favicon.png"), ThemeColor: new("#112233"),
	}, got["info-a.example"], "only the shown columns are kept")

	// 行の無い host も覚える。引くのは、まだ覚えていない host だけ。
	for range 5 {
		assert.Len(t, f.info(t, "info-a.example", "info-none.example", "info-b.example"), 2)
	}
	assert.EqualValues(t, 2, f.inner.calls.Load())
	assert.EqualValues(t, 3, f.inner.hosts.Load())

	// 期限が切れたら引き直す。
	f.now = f.now.Add(time.Minute)
	assert.Len(t, f.info(t, "info-a.example", "info-none.example"), 1)
	assert.EqualValues(t, 3, f.inner.calls.Load())
	assert.EqualValues(t, 5, f.inner.hosts.Load())

	assert.Empty(t, f.info(t))
	assert.EqualValues(t, 3, f.inner.calls.Load())
}

// Only the ticker lookup is cached: the suspension checks read FindManyByHosts
// and must see the current row.
func TestCachedInstanceRepository_FindManyByHostsIsNotCached(t *testing.T) {
	f := newInstanceInfoFixture(t, 100, "info-a.example")
	f.info(t, "info-a.example")
	require.NoError(t, testDB.Model(&model.Instance{}).Where("host = ?", "info-a.example").Update("softwareName", "changed").Error)

	rows, err := f.cache.FindManyByHosts([]string{"info-a.example"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "changed", *rows[0].SoftwareName)
	assert.Equal(t, "not shown", *rows[0].Description)
	assert.Equal(t, "misskey", *f.info(t, "info-a.example")["info-a.example"].SoftwareName, "前提: 表示用の値は期限まで残る")

	f.cache.DropLocal()
	assert.Equal(t, "changed", *f.info(t, "info-a.example")["info-a.example"].SoftwareName)
}

// A write of a shown column through this repository is visible at once; the
// bookkeeping writes of every inbound request do not drop the host.
func TestCachedInstanceRepository_WritesDropTheHost(t *testing.T) {
	const host = "info-a.example"
	shown := map[string]func(*model.Instance) *string{
		"name":            func(i *model.Instance) *string { return i.Name },
		"softwareName":    func(i *model.Instance) *string { return i.SoftwareName },
		"softwareVersion": func(i *model.Instance) *string { return i.SoftwareVersion },
		"iconUrl":         func(i *model.Instance) *string { return i.IconURL },
		"faviconUrl":      func(i *model.Instance) *string { return i.FaviconURL },
		"themeColor":      func(i *model.Instance) *string { return i.ThemeColor },
	}
	for column, get := range shown {
		t.Run(column, func(t *testing.T) {
			f := newInstanceInfoFixture(t, 100, host)
			f.info(t, host)
			require.NoError(t, f.cache.UpdateFields(host, map[string]any{column: "first"}))
			assert.Equal(t, "first", *get(f.info(t, host)[host]))
			ok, err := f.cache.UpdateFieldsIf(host, model.InstanceUpdateCondition{}, map[string]any{column: "second"})
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, "second", *get(f.info(t, host)[host]))
		})
	}

	t.Run("bookkeeping", func(t *testing.T) {
		f := newInstanceInfoFixture(t, 100, host)
		f.info(t, host)
		require.NoError(t, f.cache.UpdateFields(host, map[string]any{"latestRequestReceivedAt": time.Now()}))
		_, err := f.cache.UpdateFieldsIf(host, model.InstanceUpdateCondition{}, map[string]any{"isNotResponding": true})
		require.NoError(t, err)
		f.info(t, host)
		assert.EqualValues(t, 1, f.inner.calls.Load())
	})

	t.Run("create", func(t *testing.T) {
		f := newInstanceInfoFixture(t, 100)
		require.Empty(t, f.info(t, host))
		inst := newTestInstance("i_info_new", host)
		require.NoError(t, f.cache.Create(inst))
		t.Cleanup(func() { cleanupInstance(t, inst.ID) })
		assert.Len(t, f.info(t, host), 1)
	})
}

// A read that started before the host was dropped does not put its old row
// back.
func TestCachedInstanceRepository_ReadInFlightIsNotStored(t *testing.T) {
	const host = "info-a.example"
	drops := map[string]func(c *CachedInstanceRepository){
		"write": func(c *CachedInstanceRepository) { _ = c.UpdateFields(host, map[string]any{"name": "new"}) },
		"DropLocal": func(c *CachedInstanceRepository) {
			_ = testDB.Model(&model.Instance{}).Where("host = ?", host).Update("name", "new").Error
			c.DropLocal()
		},
	}
	for name, drop := range drops {
		t.Run(name, func(t *testing.T) {
			f := newInstanceInfoFixture(t, 100, host)
			f.inner.onRead = func() {
				f.inner.onRead = nil
				drop(f.cache)
			}
			require.Equal(t, "name of "+host, *f.info(t, host)[host].Name, "前提: 書き込みの前に読んだ")
			assert.Equal(t, "new", *f.info(t, host)[host].Name)
		})
	}
}

// A failed query is not remembered, and the hosts in the cache are still
// answered.
func TestCachedInstanceRepository_ErrorIsNotCached(t *testing.T) {
	f := newInstanceInfoFixture(t, 100, "info-a.example", "info-b.example")
	f.info(t, "info-a.example")
	f.inner.err = errors.New("db down")
	rows, err := f.cache.FindInfoByHosts([]string{"info-a.example", "info-b.example"})
	require.Error(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "info-a.example", rows[0].Host)

	f.inner.err = nil
	assert.Len(t, f.info(t, "info-a.example", "info-b.example"), 2)
}

func TestCachedInstanceRepository_IsBounded(t *testing.T) {
	f := newInstanceInfoFixture(t, 4)
	for i := range 20 {
		f.info(t, fmt.Sprintf("info-%d.example", i))
	}
	assert.Equal(t, 4, f.cache.info.Len())
}

func TestCachedInstanceRepository_ConcurrentUse(t *testing.T) {
	const host = "info-a.example"
	f := newInstanceInfoFixture(t, 100, host)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for range 20 {
				rows, err := f.cache.FindInfoByHosts([]string{host})
				if !assert.NoError(t, err) || !assert.Len(t, rows, 1) || !assert.NotNil(t, rows[0].Name) {
					return
				}
			}
		})
		wg.Go(func() {
			for j := range 5 {
				assert.NoError(t, f.cache.UpdateFields(host, map[string]any{"name": fmt.Sprintf("%d-%d", i, j)}))
			}
		})
	}
	wg.Wait()
	want, err := f.inner.FindManyByHosts([]string{host})
	require.NoError(t, err)
	assert.Equal(t, *want[0].Name, *f.info(t, host)[host].Name)
}
