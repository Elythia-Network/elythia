package repository

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createOutboundPolicyInstance(t *testing.T, id, host, route, family string) {
	t.Helper()
	require.NoError(t, NewInstanceRepository(testDB).Create(newTestInstance(id, host)))
	t.Cleanup(func() { cleanupInstance(t, id) })
	if route != "" || family != "" {
		require.NoError(t, testDB.Exec(`UPDATE "instance" SET "outboundRoute" = ?, "outboundAddressFamily" = ? WHERE id = ?`,
			route, family, id).Error)
	}
}

// 設定のある行だけを読み、port を外した小文字の名前で引ける (#4510)。
func TestCachedInstanceOutboundPolicies_LoadsOnlyTheHostsWithAPolicy(t *testing.T) {
	createOutboundPolicyInstance(t, "i_obp_1", "direct.example", OutboundRouteDirect, OutboundFamilyDefault)
	createOutboundPolicyInstance(t, "i_obp_2", "v4.example:8443", OutboundRouteDefault, OutboundFamilyIPv4)
	createOutboundPolicyInstance(t, "i_obp_3", "plain.example", "", "")

	c := NewCachedInstanceOutboundPolicies(testDB)
	require.NoError(t, c.Refresh())

	p, ok := c.Lookup("direct.example")
	require.True(t, ok)
	assert.Equal(t, InstanceOutboundPolicy{Route: OutboundRouteDirect, Family: OutboundFamilyDefault}, p)
	p, ok = c.Lookup("v4.example")
	require.True(t, ok, "port を外した名前で引ける")
	assert.Equal(t, OutboundFamilyIPv4, p.Family)
	_, ok = c.Lookup("plain.example")
	assert.False(t, ok, "既定のままの行は持たない")
	assert.Len(t, c.snap.Load().byHost, 2)
}

func TestOutboundPolicyKey(t *testing.T) {
	for in, want := range map[string]string{
		"Example.COM":       "example.com",
		"example.com:3000":  "example.com",
		"[2001:db8::1]:80":  "2001:db8::1",
		"[2001:db8::1]":     "2001:db8::1",
		"example.com.":      "example.com",
		"xn--eckve.example": "xn--eckve.example",
	} {
		assert.Equal(t, want, outboundPolicyKey(in), in)
	}
}

// 書き込んだら、返る前にこのプロセスの値を新しくし、他のプロセスへ知らせる。
func TestCachedInstanceOutboundPolicies_SetOutboundPolicy(t *testing.T) {
	createOutboundPolicyInstance(t, "i_obp_10", "set.example", "", "")
	c := NewCachedInstanceOutboundPolicies(testDB)
	require.NoError(t, c.Refresh())
	notified := 0
	c.SetInvalidationHook(func() { notified++ })

	ok, err := c.SetOutboundPolicy("set.example", InstanceOutboundPolicy{Route: OutboundRouteRelay, Family: OutboundFamilyPreferIPv6})
	require.NoError(t, err)
	require.True(t, ok)
	p, found := c.Lookup("set.example")
	require.True(t, found, "返る前に読み直している")
	assert.Equal(t, InstanceOutboundPolicy{Route: OutboundRouteRelay, Family: OutboundFamilyPreferIPv6}, p)
	assert.Equal(t, 1, notified)

	// 既定に戻すと、持たなくなる。
	ok, err = c.SetOutboundPolicy("set.example", InstanceOutboundPolicy{Route: OutboundRouteDefault, Family: OutboundFamilyDefault})
	require.NoError(t, err)
	require.True(t, ok)
	_, found = c.Lookup("set.example")
	assert.False(t, found)

	// 無いサーバーと、列に無い値。
	ok, err = c.SetOutboundPolicy("missing.example", InstanceOutboundPolicy{Route: OutboundRouteDirect, Family: OutboundFamilyDefault})
	require.NoError(t, err)
	assert.False(t, ok)
	_, err = c.SetOutboundPolicy("set.example", InstanceOutboundPolicy{Route: "tor", Family: OutboundFamilyDefault})
	assert.True(t, errors.Is(err, ErrInvalidOutboundPolicy))
	_, err = c.SetOutboundPolicy("set.example", InstanceOutboundPolicy{Route: OutboundRouteDefault, Family: "dual"})
	assert.True(t, errors.Is(err, ErrInvalidOutboundPolicy))
	assert.Equal(t, 2, notified, "失敗では知らせない")
}

// 読んだ値と一致するときだけ書く (#4511)。外れたら書かず、知らせもしない。
func TestCachedInstanceOutboundPolicies_SetOutboundPolicyIf(t *testing.T) {
	createOutboundPolicyInstance(t, "i_obp_11", "setif.example", OutboundRouteProxy, OutboundFamilyIPv4)
	c := NewCachedInstanceOutboundPolicies(testDB)
	require.NoError(t, c.Refresh())
	notified := 0
	c.SetInvalidationHook(func() { notified++ })
	read := InstanceOutboundPolicy{Route: OutboundRouteProxy, Family: OutboundFamilyIPv4}

	// 読んだ値と違う (片方だけでも) なら書かない
	for _, stale := range []InstanceOutboundPolicy{
		{Route: OutboundRouteDefault, Family: OutboundFamilyIPv4},
		{Route: OutboundRouteProxy, Family: OutboundFamilyDefault},
	} {
		ok, err := c.SetOutboundPolicyIf("setif.example", stale, InstanceOutboundPolicy{Route: OutboundRouteDirect, Family: OutboundFamilyIPv4})
		require.NoError(t, err)
		assert.False(t, ok, "%+v", stale)
	}
	p, found := c.Lookup("setif.example")
	require.True(t, found)
	assert.Equal(t, read, p)
	assert.Equal(t, 0, notified)

	ok, err := c.SetOutboundPolicyIf("setif.example", read, InstanceOutboundPolicy{Route: OutboundRouteDirect, Family: OutboundFamilyIPv4})
	require.NoError(t, err)
	require.True(t, ok)
	p, _ = c.Lookup("setif.example")
	assert.Equal(t, InstanceOutboundPolicy{Route: OutboundRouteDirect, Family: OutboundFamilyIPv4}, p)
	assert.Equal(t, 1, notified)

	ok, err = c.SetOutboundPolicyIf("missing.example", read, read)
	require.NoError(t, err)
	assert.False(t, ok)
	_, err = c.SetOutboundPolicyIf("setif.example", read, InstanceOutboundPolicy{Route: "tor", Family: OutboundFamilyDefault})
	assert.True(t, errors.Is(err, ErrInvalidOutboundPolicy))
}

// 列の検査 (CHECK) が、列に無い値を DB の側でも断る。
func TestInstanceOutboundPolicy_ColumnsRejectUnknownValues(t *testing.T) {
	createOutboundPolicyInstance(t, "i_obp_20", "check.example", "", "")
	assert.Error(t, testDB.Exec(`UPDATE "instance" SET "outboundRoute" = 'tor' WHERE id = 'i_obp_20'`).Error)
	assert.Error(t, testDB.Exec(`UPDATE "instance" SET "outboundAddressFamily" = 'dual' WHERE id = 'i_obp_20'`).Error)
}

// 古くなった値は、読み手を待たせずに裏で読み直す。他のプロセスからの知らせ
// (Invalidate) も同じ。
func TestCachedInstanceOutboundPolicies_ReloadsInTheBackground(t *testing.T) {
	createOutboundPolicyInstance(t, "i_obp_30", "bg.example", OutboundRouteProxy, OutboundFamilyDefault)
	now := time.Unix(1_000_000, 0)
	c := NewCachedInstanceOutboundPolicies(testDB)
	c.now = func() time.Time { return now }

	// 最初の引きは何も持たずに答え、裏で読む。
	_, ok := c.Lookup("bg.example")
	assert.False(t, ok)
	c.wait()
	p, ok := c.Lookup("bg.example")
	require.True(t, ok)
	assert.Equal(t, OutboundRouteProxy, p.Route)

	// 他のプロセスが書いた値は、TTL の間は見えず、過ぎたら裏で読み直す。
	require.NoError(t, testDB.Exec(`UPDATE "instance" SET "outboundRoute" = 'direct' WHERE id = 'i_obp_30'`).Error)
	p, _ = c.Lookup("bg.example")
	assert.Equal(t, OutboundRouteProxy, p.Route)
	c.wait()
	now = now.Add(defaultOutboundPolicyTTL)
	p, _ = c.Lookup("bg.example")
	assert.Equal(t, OutboundRouteProxy, p.Route, "読み直しを待たずに古い値で答える")
	c.wait()
	p, _ = c.Lookup("bg.example")
	assert.Equal(t, OutboundRouteDirect, p.Route)

	// 知らせを受けたら、TTL を待たずに読み直す。
	require.NoError(t, testDB.Exec(`UPDATE "instance" SET "outboundRoute" = 'relay' WHERE id = 'i_obp_30'`).Error)
	c.Invalidate()
	c.wait()
	p, _ = c.Lookup("bg.example")
	assert.Equal(t, OutboundRouteRelay, p.Route)

	// DropLocal は捨てずに、その場で読み直す (捨てると既定の経路に戻る)。
	require.NoError(t, testDB.Exec(`UPDATE "instance" SET "outboundRoute" = 'proxy' WHERE id = 'i_obp_30'`).Error)
	c.DropLocal()
	p, ok = c.Lookup("bg.example")
	require.True(t, ok)
	assert.Equal(t, OutboundRouteProxy, p.Route)
}

// port だけが違う行が複数あれば、port の無い行を使う。引く側の名前の形
// (大文字、末尾のドット、port) は問わない。
func TestCachedInstanceOutboundPolicies_RowsOfTheSameName(t *testing.T) {
	createOutboundPolicyInstance(t, "i_obp_40", "dup.example:8443", OutboundRouteDirect, OutboundFamilyDefault)
	createOutboundPolicyInstance(t, "i_obp_41", "dup.example", OutboundRouteProxy, OutboundFamilyDefault)
	createOutboundPolicyInstance(t, "i_obp_42", "dup2.example:9000", OutboundRouteRelay, OutboundFamilyDefault)
	createOutboundPolicyInstance(t, "i_obp_43", "dup2.example:8000", OutboundRouteDirect, OutboundFamilyDefault)
	c := NewCachedInstanceOutboundPolicies(testDB)
	require.NoError(t, c.Refresh())

	for _, h := range []string{"dup.example", "DUP.example.", "dup.example:443"} {
		p, ok := c.Lookup(h)
		require.True(t, ok, h)
		assert.Equal(t, OutboundRouteProxy, p.Route, h)
	}
	p, _ := c.Lookup("dup2.example")
	assert.Equal(t, OutboundRouteDirect, p.Route, "どちらも port 付きなら host の小さい行")
}

// 読めない間は前の値で答え、outboundPolicyRetry の間は読みに行かない。
func TestCachedInstanceOutboundPolicies_BacksOffWhileTheDatabaseFails(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	c := NewCachedInstanceOutboundPolicies(testDB)
	c.now = func() time.Time { return now }
	var calls atomic.Int32
	var fail atomic.Bool
	c.loadFn = func() (map[string]InstanceOutboundPolicy, error) {
		calls.Add(1)
		if fail.Load() {
			// 読んでいる最中にも要求は来る。接続の待ちで、読み込みには時間もかかる。
			c.Lookup("a.example")
			now = now.Add(2 * outboundPolicyRetry)
			return nil, errors.New("db down")
		}
		return map[string]InstanceOutboundPolicy{"a.example": {Route: OutboundRouteDirect, Family: OutboundFamilyDefault}}, nil
	}
	require.NoError(t, c.Refresh())
	fail.Store(true)
	now = now.Add(defaultOutboundPolicyTTL)
	c.Lookup("a.example")
	c.wait()
	require.Equal(t, int32(2), calls.Load())

	for range 5 {
		p, ok := c.Lookup("a.example")
		require.True(t, ok, "前の値で答える")
		assert.Equal(t, OutboundRouteDirect, p.Route)
		c.wait()
	}
	assert.Equal(t, int32(2), calls.Load(), "失敗の直後は読みに行かない")

	now = now.Add(outboundPolicyRetry)
	c.Lookup("a.example")
	c.wait()
	assert.Equal(t, int32(3), calls.Load(), "失敗から間を置いたら試す")
}

// 読み直しの最中に来た知らせは、終わった後にもう 1 回読んで拾う。
func TestCachedInstanceOutboundPolicies_InvalidateDuringAReload(t *testing.T) {
	c := NewCachedInstanceOutboundPolicies(testDB)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c.loadFn = func() (map[string]InstanceOutboundPolicy, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return map[string]InstanceOutboundPolicy{}, nil
		}
		return map[string]InstanceOutboundPolicy{"late.example": {Route: OutboundRouteProxy, Family: OutboundFamilyDefault}}, nil
	}
	c.Invalidate()
	<-started
	c.Invalidate()
	close(release)
	c.wait()
	assert.Equal(t, int32(2), calls.Load())
	_, ok := c.Lookup("late.example")
	assert.True(t, ok)
}

// 古くなったための読み直しは、走っている読み込みがあれば重ねない。
func TestCachedInstanceOutboundPolicies_StaleLookupsShareOneLoad(t *testing.T) {
	now := time.Unix(3_000_000, 0)
	c := NewCachedInstanceOutboundPolicies(testDB)
	c.now = func() time.Time { return now }
	var calls atomic.Int32
	c.loadFn = func() (map[string]InstanceOutboundPolicy, error) {
		if calls.Add(1) == 2 {
			// TTL の切れた読み込みの最中に、他の要求も古い値を見る。
			c.Lookup("a.example")
			c.Lookup("b.example")
		}
		return map[string]InstanceOutboundPolicy{}, nil
	}
	require.NoError(t, c.Refresh())
	now = now.Add(defaultOutboundPolicyTTL)
	c.Lookup("a.example")
	c.wait()
	assert.Equal(t, int32(2), calls.Load())
}
