package nativeprivateaccess

import (
	"context"
	"sync"
)

// sessionGate serializes the grants of one CLI session in this process before they take a database connection: queued
// on the session's row lock each would hold a pooled connection, and a burst would use up the pool. The row lock still
// orders grants across server processes.
type sessionGate struct {
	mu    sync.Mutex
	gates map[string]*gateSlot
}

type gateSlot struct {
	token   chan struct{}
	waiters int
}

// enter returns once key is free, or ctx's error; the returned function releases it and must be called exactly once.
func (g *sessionGate) enter(ctx context.Context, key string) (func(), error) {
	g.mu.Lock()
	if g.gates == nil {
		g.gates = map[string]*gateSlot{}
	}
	slot := g.gates[key]
	if slot == nil {
		slot = &gateSlot{token: make(chan struct{}, 1)}
		g.gates[key] = slot
	}
	slot.waiters++
	g.mu.Unlock()
	leave := func() {
		g.mu.Lock()
		if slot.waiters--; slot.waiters == 0 {
			delete(g.gates, key)
		}
		g.mu.Unlock()
	}
	select {
	case slot.token <- struct{}{}:
		return func() { <-slot.token; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
