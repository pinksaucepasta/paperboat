//go:build linux

package mobile

import (
	"sync"
	"time"
)

// The "transfers" event: what is moving right now, over every send, download and background receive together. The
// Android foreground service and its notification follow this one event (start while active > 0, stop at 0) instead of
// adding up the per-transfer "transfer" events, which a transfer that stopped without a final one would leave running.

const liveEventEvery = 500 * time.Millisecond // byte totals at most twice a second; a change in how many are active is sent at once

// liveTransfers tracks the transfers in progress. The zero value is ready.
type liveTransfers struct {
	mu      sync.Mutex
	items   map[string]liveTransfer
	lastAt  time.Time
	lastNum int
}

type liveTransfer struct {
	name       string
	sent, size int64
	incoming   bool
}

// emitTransfer sends one "transfer" event, and the "transfers" event when it changed what is in progress.
func (c *Core) emitTransfer(fields map[string]any) {
	c.emit("transfer", fields)
	id, _ := fields["transferId"].(string)
	switch fields["state"] {
	case "preparing", "sending", "waiting":
		name, _ := fields["name"].(string)
		sent, _ := fields["sent"].(int64)
		size, _ := fields["size"].(int64)
		incoming, _ := fields["incoming"].(bool)
		c.live.set(id, liveTransfer{name, sent, size, incoming}, c)
	default:
		c.live.drop(c, id)
	}
}

// forgetLive drops transfers that ended without a final event (a background receive that was stopped).
func (c *Core) forgetLive(ids ...string) { c.live.drop(c, ids...) }

func (l *liveTransfers) set(id string, t liveTransfer, c *Core) {
	l.mu.Lock()
	if l.items == nil {
		l.items = map[string]liveTransfer{}
	}
	l.items[id] = t
	l.publish(c, false)
}

func (l *liveTransfers) drop(c *Core, ids ...string) {
	l.mu.Lock()
	changed := false
	for _, id := range ids {
		if _, ok := l.items[id]; ok {
			delete(l.items, id)
			changed = true
		}
	}
	if !changed {
		l.mu.Unlock()
		return
	}
	l.publish(c, true)
}

// publish emits the totals (l.mu is held; it is released here). The emit happens under the lock so two goroutines
// cannot send their totals in the opposite order and leave the service believing a stale count.
func (l *liveTransfers) publish(c *Core, force bool) {
	now := time.Now()
	if !force && len(l.items) == l.lastNum && now.Sub(l.lastAt) < liveEventEvery {
		l.mu.Unlock()
		return
	}
	defer l.mu.Unlock()
	l.lastAt, l.lastNum = now, len(l.items)
	fields := map[string]any{"active": len(l.items), "incoming": 0, "outgoing": 0, "sent": int64(0), "size": int64(0)}
	for _, t := range l.items {
		key := "outgoing"
		if t.incoming {
			key = "incoming"
		}
		fields[key] = fields[key].(int) + 1
		fields["sent"] = fields["sent"].(int64) + t.sent
		fields["size"] = fields["size"].(int64) + t.size
		fields["name"] = t.name
	}
	if len(l.items) != 1 {
		delete(fields, "name")
	}
	c.emit("transfers", fields)
}
