package usermachines

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// One inventory change wakes every daemon of an account and each lists its machines. Identical requests share a
// computation that started at most inventoryShareWindow before them, and at most inventoryMaxRunning run per key, so one
// account cannot hold the whole connection pool. A request waits for at most one computation, never a queued next one.
const (
	inventoryShareWindow = time.Second
	inventoryMaxRunning  = 2
)

type inventoryFlights struct {
	mu   sync.Mutex
	keys map[inventoryKey][]*inventoryFlight // the running computations of each key, oldest first
	now  func() time.Time                    // nil: time.Now
}

type inventoryKey struct {
	account string
	token   string // a scoped API token's id: its list is its own (auth.ScopedToken)
	scoped  bool
	scope   workspace.Scope
	opts    string
}

type inventoryFlight struct {
	started time.Time
	done    chan struct{}
	items   []UserMachine
	total   int
	err     error
}

// inventoryComputeTimeout bounds a shared computation, which no single caller's cancellation stops.
const inventoryComputeTimeout = 30 * time.Second

func (o InventoryOptions) key() string {
	closed := "-"
	if o.Closed != nil {
		closed = fmt.Sprint(*o.Closed)
	}
	after := "-"
	if o.After != nil {
		after = fmt.Sprintf("%q|%q", o.After.Key, o.After.ID)
	}
	return fmt.Sprintf("%d|%d|%q|%q|%q|%s|%q|%s|%q|%q|%q", o.Limit, o.Offset, o.Q, o.State, o.Owner, closed, o.MachineID, after, o.Platform, o.Tag, o.Source)
}

func (f *inventoryFlights) do(ctx context.Context, key inventoryKey, compute func(context.Context) ([]UserMachine, int, error)) ([]UserMachine, int, error) {
	now := time.Now
	if f.now != nil {
		now = f.now
	}
	f.mu.Lock()
	if f.keys == nil {
		f.keys = map[inventoryKey][]*inventoryFlight{}
	}
	running := f.keys[key]
	var flight *inventoryFlight
	if len(running) > 0 {
		flight = running[len(running)-1]
	}
	if flight == nil || (now().Sub(flight.started) > inventoryShareWindow && len(running) < inventoryMaxRunning) {
		flight = &inventoryFlight{started: now(), done: make(chan struct{})}
		f.keys[key] = append(running, flight)
		// The values of this request (workspace selection) without its cancellation; bounded on its own.
		computeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inventoryComputeTimeout)
		go func() {
			defer safego.Report()
			defer cancel()
			flight.items, flight.total, flight.err = compute(computeCtx)
			close(flight.done)
			f.mu.Lock()
			rest := f.keys[key][:0]
			for _, other := range f.keys[key] {
				if other != flight {
					rest = append(rest, other)
				}
			}
			if len(rest) == 0 {
				delete(f.keys, key)
			} else {
				f.keys[key] = rest
			}
			f.mu.Unlock()
		}()
	}
	f.mu.Unlock()
	select {
	case <-flight.done:
		if flight.err != nil {
			return nil, 0, flight.err
		}
		return append(make([]UserMachine, 0, len(flight.items)), flight.items...), flight.total, nil
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
}
