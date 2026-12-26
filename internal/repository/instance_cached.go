package repository

import (
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/elythia-network/elythia/internal/model"
)

const (
	// instanceInfoTTL is how long FindInfoByHosts may answer from memory. 行が
	// 無いホストも同じ長さだけ覚える。
	//
	// 投稿や利用者に添える表示用の値 (名前・ソフトウェア・アイコン・テーマ色) なので、
	// 短い間だけ古い値を許す。このプロセスの書き込みはすぐに反映し、ほかのプロセスの
	// 書き込み (連合先の情報の取り直し) が届くまでの長さだけがこれで決まる。
	instanceInfoTTL = time.Minute
	// instanceInfoMaxHosts caps the remembered hosts. 1 件は 6 つの短い文字列なので、
	// 上限まで埋まっても数 MB に収まる。
	instanceInfoMaxHosts = 10000
)

// CachedInstanceRepository is an InstanceRepository that also answers
// FindInfoByHosts, the per-page lookup of the note and user packers, from a
// bounded cache with a short TTL.
//
// **ほかの読み取りはキャッシュしない。** FindManyByHosts は配送停止・受信拒否の
// 判定 (core/federation.SuspendedChecker) も使うので、古い値を返さない。
type CachedInstanceRepository struct {
	InstanceRepository
	ttl time.Duration
	now func() time.Time

	// mu は gen の確認と info への格納を 1 つにまとめる。
	mu sync.Mutex
	// gen は捨てるたびに進む。捨てる前に始まった読み込みの結果を積まないために使う。
	gen  uint64
	info *lru.Cache[string, instanceInfo]
}

type instanceInfo struct {
	// row は表示用の列だけを持つ行。nil は、その host の行が無いことを表す。
	row       *model.Instance
	expiresAt time.Time
}

// NewCachedInstanceRepository wraps inner.
func NewCachedInstanceRepository(inner InstanceRepository) *CachedInstanceRepository {
	return newCachedInstanceRepository(inner, instanceInfoTTL, instanceInfoMaxHosts, time.Now)
}

func newCachedInstanceRepository(inner InstanceRepository, ttl time.Duration, maxHosts int, now func() time.Time) *CachedInstanceRepository {
	// 失敗するのは上限が 0 以下のときだけで、呼び出し側はどれも正の値を渡す。
	info, _ := lru.New[string, instanceInfo](maxHosts)
	return &CachedInstanceRepository{InstanceRepository: inner, ttl: ttl, now: now, info: info}
}

// FindInfoByHosts returns the rows of the given hosts with only the columns
// shown next to a remote user filled in: host, name, softwareName,
// softwareVersion, iconUrl, faviconUrl and themeColor. The rows may be up to
// instanceInfoTTL old and are shared, so callers must not modify them. When
// the query for the hosts missing from the cache fails, the cached rows are
// returned with the error.
func (c *CachedInstanceRepository) FindInfoByHosts(hosts []string) ([]*model.Instance, error) {
	rows := make([]*model.Instance, 0, len(hosts))
	var missing []string
	now := c.now()
	for _, h := range hosts {
		e, ok := c.info.Get(h)
		switch {
		case !ok || !now.Before(e.expiresAt):
			missing = append(missing, h)
		case e.row != nil:
			rows = append(rows, e.row)
		}
	}
	if len(missing) == 0 {
		return rows, nil
	}
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	found, err := c.InstanceRepository.FindManyByHosts(missing)
	if err != nil {
		return rows, err
	}
	fetched := make(map[string]*model.Instance, len(found))
	for _, inst := range found {
		row := &model.Instance{
			Host:            inst.Host,
			Name:            inst.Name,
			SoftwareName:    inst.SoftwareName,
			SoftwareVersion: inst.SoftwareVersion,
			IconURL:         inst.IconURL,
			FaviconURL:      inst.FaviconURL,
			ThemeColor:      inst.ThemeColor,
		}
		fetched[inst.Host] = row
		rows = append(rows, row)
	}
	expiresAt := c.now().Add(c.ttl)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen {
		for _, h := range missing {
			c.info.Add(h, instanceInfo{row: fetched[h], expiresAt: expiresAt})
		}
	}
	return rows, nil
}

// DropLocal drops every remembered host of this process (docs/architecture.md
// 4.4).
func (c *CachedInstanceRepository) DropLocal() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.info.Purge()
}

func (c *CachedInstanceRepository) dropHost(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.info.Remove(host)
}

// Create drops the remembered absence of the host. 書けたかどうかに依らず捨てる。
// COMMIT の後に接続が切れると、書けていてもエラーになる。
func (c *CachedInstanceRepository) Create(i *model.Instance) error {
	defer c.dropHost(i.Host)
	return c.InstanceRepository.Create(i)
}

// UpdateFields drops the host when a shown column may have changed.
func (c *CachedInstanceRepository) UpdateFields(host string, fields map[string]any) error {
	if changesInstanceInfo(fields) {
		defer c.dropHost(host)
	}
	return c.InstanceRepository.UpdateFields(host, fields)
}

// UpdateFieldsIf is UpdateFields under a condition.
func (c *CachedInstanceRepository) UpdateFieldsIf(host string, cond model.InstanceUpdateCondition, fields map[string]any) (bool, error) {
	if changesInstanceInfo(fields) {
		defer c.dropHost(host)
	}
	return c.InstanceRepository.UpdateFieldsIf(host, cond, fields)
}

// changesInstanceInfo reports whether fields sets a column of FindInfoByHosts.
// 受信のたびに更新する列 (latestRequestReceivedAt など) では捨てない。
func changesInstanceInfo(fields map[string]any) bool {
	for _, column := range []string{"name", "softwareName", "softwareVersion", "iconUrl", "faviconUrl", "themeColor"} {
		if _, ok := fields[column]; ok {
			return true
		}
	}
	return false
}
