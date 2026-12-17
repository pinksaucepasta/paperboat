package edgehttp

import (
	"context"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

// A machine's carrier to this edge closes now and then (peer goaway, keepalive loss, a worker
// handover) and the machine dials a new one within about a second (connector retrySlot/repair). A
// request that lands in that gap used to get an instant 503/502 although the route comes back at
// once. Like cloudflared, which keeps serving through one connection's loss, the edge now holds such
// a request briefly for the re-attach. It waits only for a route that lost its carrier recently, so a
// route that was never here (or is long gone) still answers at once.
const (
	// carrierReattachWindow is how long after a carrier loss a request may wait for its route.
	carrierReattachWindow = 30 * time.Second
	// carrierReattachWait bounds one request's wait. Region edge logs (2026-12-07) show a machine's
	// re-dial plus admission taking 8-9 s; the tunnel open timeout (10 s) bounds it there anyway.
	carrierReattachWait = 10 * time.Second
	// carrierDetachedWindow is how long a tunnel whose carrier was lost here, and has none attached, counts as a machine
	// gone rather than a tunnel starting: the server keeps listing the route (as pending) until the machine's carrier
	// attachment expires, about 2 min after a daemon stop on 12-17 (G-17). A tunnel never attached here is starting.
	carrierDetachedWindow = 5 * time.Minute
	carrierReattachPoll   = 50 * time.Millisecond
	// lostCarriersMax caps the remembered losses (about 100 bytes each); large enough that a worker
	// handover closing every carrier at once still records them all.
	lostCarriersMax = 1 << 17
)

// lostCarriers remembers when each route key last lost a carrier. Zero value is ready to use.
type lostCarriers struct {
	mu     sync.Mutex
	at     map[string]time.Time
	now    func() time.Time
	pruned time.Time // last sweep of expired entries
}

func (l *lostCarriers) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *lostCarriers) mark(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if l.at == nil {
		l.at = make(map[string]time.Time)
	}
	// Sweep expired entries once per window (and whenever the cap is reached), so the map holds only recent losses.
	if len(l.at) >= lostCarriersMax || now.Sub(l.pruned) > carrierReattachWindow {
		l.pruned = now
		for k, t := range l.at {
			if now.Sub(t) > carrierDetachedWindow {
				delete(l.at, k)
			}
		}
		if len(l.at) >= lostCarriersMax {
			return // bounded: an unusual burst simply skips the wait for the overflow
		}
	}
	l.at[key] = now
}

// recent reports a loss within carrierReattachWindow: a request may wait for the re-attach.
func (l *lostCarriers) recent(key string) bool { return l.within(key, carrierReattachWindow) }

// within reports whether key lost a carrier at most window ago (window <= carrierDetachedWindow, the retention).
func (l *lostCarriers) within(key string, window time.Duration) bool {
	if l == nil || key == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.at[key]
	if !ok {
		return false
	}
	age := l.clock().Sub(t)
	if age > carrierDetachedWindow {
		delete(l.at, key)
	}
	return age <= window
}

// serverDone reports whether a carrier connection has closed, as opposed to a route withdrawn from a live one.
func serverDone(server *datacarrier.Server) bool {
	if server == nil {
		return false
	}
	select {
	case <-server.Done():
		return true
	default:
		return false
	}
}

// awaitCarrier polls ready until it reports true, ctx ends or wait passes.
func awaitCarrier(ctx context.Context, wait time.Duration, ready func() bool) bool {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(carrierReattachPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return ready()
		case <-tick.C:
			if ready() {
				return true
			}
		}
	}
}
