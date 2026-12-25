package machineevents

import (
	"sync"
	"time"
)

// Cache keeps values read from the database until a notification says that one of the rows behind them changed. It is
// only as good as the notifications, so it holds nothing while the hub is not listening, forgets everything when the
// LISTEN connection starts, fails or is replaced (Hub.listen asks it every session whether it still lives), and reads a
// value again after maxAge whatever happened. Prior art: Teleport's cache, fed by a watcher and bypassed while that is
// unhealthy (lib/cache/cache.go, acquireReadGuard).
type Cache[V any] struct {
	maxAge    time.Duration
	mu        sync.Mutex
	listening bool
	entries   map[string]*cached[V]
	byKey     map[string]map[string]struct{} // notification key -> entries it ends
}

type cached[V any] struct {
	value V
	keys  []string
	at    time.Time // zero while the value is being read
}

// invalidated is what the hub tells every cache.
type invalidated interface {
	drop(key string)
	reset(listening bool)
	expire(now time.Time)
}

// NewCache returns a cache fed by the hub's notifications. Create it before the hub listens.
func NewCache[V any](h *Hub, maxAge time.Duration) *Cache[V] {
	c := &Cache[V]{maxAge: maxAge, entries: map[string]*cached[V]{}, byKey: map[string]map[string]struct{}{}}
	h.mu.Lock()
	h.caches = append(h.caches, c)
	h.mu.Unlock()
	return c
}

// Get returns the value of id, if one is held.
func (c *Cache[V]) Get(id string) (value V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[id]; c.listening && e != nil && time.Since(e.at) < c.maxAge {
		return e.value, true
	}
	return value, false
}

// Begin must be called before the value of id is read from the database; the function it returns stores the value. A
// notification for one of keys in between makes that a no-op: the read may have seen the rows as they were before it.
func (c *Cache[V]) Begin(id string, keys ...string) (store func(V)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.listening {
		return func(V) {}
	}
	c.remove(id)
	e := &cached[V]{keys: keys}
	c.entries[id] = e
	for _, key := range keys {
		if c.byKey[key] == nil {
			c.byKey[key] = map[string]struct{}{}
		}
		c.byKey[key][id] = struct{}{}
	}
	return func(value V) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.entries[id] == e {
			e.value, e.at = value, time.Now()
		}
	}
}

func (c *Cache[V]) remove(id string) {
	e := c.entries[id]
	if e == nil {
		return
	}
	delete(c.entries, id)
	for _, key := range e.keys {
		delete(c.byKey[key], id)
		if len(c.byKey[key]) == 0 {
			delete(c.byKey, key)
		}
	}
}

func (c *Cache[V]) drop(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.byKey[key] {
		c.remove(id)
	}
}

func (c *Cache[V]) reset(listening bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listening = listening
	clear(c.entries)
	clear(c.byKey)
}

// expire forgets what nobody asked for in time, and reads that never finished.
func (c *Cache[V]) expire(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, e := range c.entries {
		if now.Sub(e.at) >= c.maxAge {
			c.remove(id)
		}
	}
}
