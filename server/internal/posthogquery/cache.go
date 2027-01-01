package posthogquery

import (
	"sync"
	"time"
)

// Cache keeps what was read for a while, so that several operators share one read. Its zero value is ready.
type Cache struct {
	mu    sync.Mutex
	kept  map[string]cached
	locks map[string]*sync.Mutex
}

type cached struct {
	at    time.Time
	value any
}

// Get returns the fresh cache entry for key or runs fetch once (concurrent callers wait for it).
func (c *Cache) Get(key string, ttl time.Duration, now func() time.Time, fetch func() (any, error)) (any, error) {
	c.mu.Lock()
	if c.kept == nil {
		c.kept, c.locks = map[string]cached{}, map[string]*sync.Mutex{}
	}
	lock := c.locks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		c.locks[key] = lock
	}
	c.mu.Unlock()
	lock.Lock() // one fetch per key; waiters read the fresh cache entry
	defer lock.Unlock()
	c.mu.Lock()
	hit, ok := c.kept[key]
	c.mu.Unlock()
	if ok && now().Sub(hit.at) < ttl {
		return hit.value, nil
	}
	value, err := fetch()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.kept[key] = cached{at: now(), value: value}
	c.mu.Unlock()
	return value, nil
}
