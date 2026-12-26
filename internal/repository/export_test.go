package repository

import (
	"time"

	"github.com/elythia-network/elythia/internal/model"
	"gorm.io/gorm"
)

// SharedTestDB exposes the package's test DB (opened by TestMain)
// to the external repository_test package.
func SharedTestDB() *gorm.DB { return testDB }

// EmojiKeyWaiters reports how many callers are waiting on the in-flight fetch
// of k (0 when none is in flight).
func EmojiKeyWaiters(c *CachedEmojiRepository, k model.EmojiKey) int {
	c.keys.mu.Lock()
	defer c.keys.mu.Unlock()
	if f, ok := c.keys.inflight[k]; ok {
		return f.waiters
	}
	return 0
}

// EmojiKeyByIDCount reports the size of the id → key index.
func EmojiKeyByIDCount(c *CachedEmojiRepository) int {
	c.keys.mu.Lock()
	defer c.keys.mu.Unlock()
	return len(c.keys.byID)
}

// SetEmojiInvalidationDrainTimeout overrides the queue's drain timeout.
func SetEmojiInvalidationDrainTimeout(q *EmojiInvalidationQueue, d time.Duration) {
	q.drainTimeout = d
}

// UserCacheSizes returns the number of entries of the users, profiles and
// byURI maps and of the URI index of a CachedUserRepository.
func UserCacheSizes(c *CachedUserRepository) (users, profiles, uris, uriIndex int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, list := range c.urisByID {
		uriIndex += len(list)
	}
	return len(c.users), len(c.profiles), len(c.byURI), uriIndex
}

// UserCacheMarks returns the number of invalidation marks (by user id and by
// URI) of a CachedUserRepository.
func UserCacheMarks(c *CachedUserRepository) (ids, uris int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.invalidatedAt), len(c.uriInvalidatedAt)
}

// AgeUserCache makes every entry, mark and sweep of c d older.
func AgeUserCache(c *CachedUserRepository, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.users {
		e.expiresAt = e.expiresAt.Add(-d)
		c.users[k] = e
	}
	for k, e := range c.profiles {
		e.expiresAt = e.expiresAt.Add(-d)
		c.profiles[k] = e
	}
	for k, e := range c.byURI {
		e.expiresAt = e.expiresAt.Add(-d)
		c.byURI[k] = e
	}
	for k, t := range c.invalidatedAt {
		c.invalidatedAt[k] = t.Add(-d)
	}
	for k, t := range c.uriInvalidatedAt {
		c.uriInvalidatedAt[k] = t.Add(-d)
	}
	c.sweptAt = c.sweptAt.Add(-d)
}

// UserCacheSweptAt returns when c last dropped its expired entries.
func UserCacheSweptAt(c *CachedUserRepository) time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sweptAt
}
