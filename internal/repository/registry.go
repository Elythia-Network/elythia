package repository

import (
	"encoding/json"
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// RegistryRepository provides data access for the `registry_item` table.
type RegistryRepository interface {
	// Get returns the value for a key+scope+domain combination.
	Get(userID, key string, scope []string, domain *string) (*model.RegistryItem, error)
	// Set upserts a registry item.
	Set(item *model.RegistryItem) error
	// GetAll returns all items for the user+scope+domain.
	GetAll(userID string, scope []string, domain *string) ([]*model.RegistryItem, error)
	// Keys returns the distinct keys for user+scope+domain.
	Keys(userID string, scope []string, domain *string) ([]string, error)
	// KeysWithType returns all keys with their value types for user+scope+domain.
	KeysWithType(userID string, scope []string, domain *string) (map[string]string, error)
	// Remove deletes a registry item.
	Remove(userID, key string, scope []string, domain *string) error
	// ScopesWithDomain returns the distinct (scope, domain) pairs that userID has.
	// i/registry/scopes-with-domain で返す要素のベースになる。
	ScopesWithDomain(userID string) ([]model.RegistryScopeDomain, error)
}

type registryRepository struct {
	db *gorm.DB
}

// NewRegistryRepository creates a new RegistryRepository.
func NewRegistryRepository(db *gorm.DB) RegistryRepository {
	return &registryRepository{db: db}
}

func (r *registryRepository) scopeQuery(q *gorm.DB, scope []string, domain *string) *gorm.DB {
	q = q.Where("scope = ?", model.StringArray(scope))
	if domain == nil {
		q = q.Where("domain IS NULL")
	} else {
		q = q.Where("domain = ?", *domain)
	}
	return q
}

func (r *registryRepository) Get(userID, key string, scope []string, domain *string) (*model.RegistryItem, error) {
	if !storable(userID) || !storable(key) || !allStorable(scope) || (domain != nil && !storable(*domain)) {
		return nil, ErrNotFound
	}
	var item model.RegistryItem
	q := r.db.Where("\"userId\" = ? AND key = ?", userID, key)
	q = r.scopeQuery(q, scope, domain)
	if err := q.First(&item).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// registryLockNamespace keeps the advisory lock key of Set from colliding with
// other features that lock on a hashed string.
const registryLockNamespace = 4574

// Set は検索してから書くので、同じキーを同時に書くと行が 2 つできる。本家と同じく
// 表に一意制約は無い (TS 版から引き継いだ DB には重複がありうる) ので、キーごとの
// アドバイザリロックで直列にする。トランザクション版なので、commit / rollback で
// 自動的に外れる。
func (r *registryRepository) Set(item *model.RegistryItem) error {
	// 区切りの曖昧さが無いよう JSON にする。domain の nil と空文字も区別される。
	lockKey, err := json.Marshal([]any{item.UserID, item.Key, []string(item.Scope), item.Domain})
	if err != nil {
		return err
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?, hashtext(?))`,
			registryLockNamespace, string(lockKey)).Error; err != nil {
			return err
		}
		var existing model.RegistryItem
		q := tx.Where("\"userId\" = ? AND key = ?", item.UserID, item.Key)
		q = r.scopeQuery(q, item.Scope, item.Domain)
		err := q.First(&existing).Error
		if IsNotFound(err) {
			return tx.Create(item).Error
		}
		// **DB 障害を「無い」に丸めない。** 丸めると、既にあるキーの行をもう 1 つ作る。
		if err != nil {
			return err
		}
		return tx.Model(&existing).Updates(map[string]any{
			"value":     item.Value,
			"updatedAt": time.Now(),
		}).Error
	})
}

func (r *registryRepository) GetAll(userID string, scope []string, domain *string) ([]*model.RegistryItem, error) {
	// 列に入らない値はどの行とも一致しえない (#3025)。**引く前に弾く** —
	// 比較の右辺に載せるとクエリごと落ちて 500 になる。
	if !storable(userID) || !allStorable(scope) || (domain != nil && !storable(*domain)) {
		return nil, nil
	}
	var items []*model.RegistryItem
	q := r.db.Where("\"userId\" = ?", userID)
	q = r.scopeQuery(q, scope, domain)
	if err := q.Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

func (r *registryRepository) KeysWithType(userID string, scope []string, domain *string) (map[string]string, error) {
	// 列に入らない値はどの行とも一致しえない (#3025)。**引く前に弾く** —
	// 比較の右辺に載せるとクエリごと落ちて 500 になる。
	if !storable(userID) || !allStorable(scope) || (domain != nil && !storable(*domain)) {
		return nil, nil
	}
	// 型は DB に答えさせ、value は運ばない (#4584)。クライアントの設定の全体が
	// 入っていることがある。
	var rows []struct {
		Key  string
		Type string
	}
	q := r.db.Model(&model.RegistryItem{}).Where("\"userId\" = ?", userID)
	q = r.scopeQuery(q, scope, domain)
	if err := q.Select(`"key", COALESCE(jsonb_typeof("value"), 'null') AS "type"`).Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]string, len(rows))
	for _, row := range rows {
		result[row.Key] = row.Type
	}
	return result, nil
}

func (r *registryRepository) Keys(userID string, scope []string, domain *string) ([]string, error) {
	// 列に入らない値はどの行とも一致しえない (#3025)。KeysWithType と同じ。
	if !storable(userID) || !allStorable(scope) || (domain != nil && !storable(*domain)) {
		return nil, nil
	}
	keys := []string{}
	q := r.db.Model(&model.RegistryItem{}).Where("\"userId\" = ?", userID)
	q = r.scopeQuery(q, scope, domain)
	// 表に一意制約は無く、TS 版から引き継いだ DB には同じキーの行が 2 つありうる。
	if err := q.Distinct().Pluck("key", &keys).Error; err != nil {
		return nil, err
	}
	return keys, nil
}

func (r *registryRepository) Remove(userID, key string, scope []string, domain *string) error {
	// 列に入らない値はどの行とも一致しえない (#3025)。**引く前に弾く** —
	// 比較の右辺に載せるとクエリごと落ちて 500 になる。
	if !storable(userID) || !storable(key) || !allStorable(scope) || (domain != nil && !storable(*domain)) {
		return nil
	}
	q := r.db.Where("\"userId\" = ? AND key = ?", userID, key)
	q = r.scopeQuery(q, scope, domain)
	return q.Delete(&model.RegistryItem{}).Error
}

func (r *registryRepository) ScopesWithDomain(userID string) ([]model.RegistryScopeDomain, error) {
	var items []*model.RegistryItem
	if err := r.db.
		Select(`DISTINCT "scope", "domain"`).
		Where(`"userId" = ?`, userID).
		Find(&items).Error; err != nil {
		return nil, err
	}
	out := make([]model.RegistryScopeDomain, 0, len(items))
	for _, it := range items {
		out = append(out, model.RegistryScopeDomain{Scope: []string(it.Scope), Domain: it.Domain})
	}
	return out, nil
}
