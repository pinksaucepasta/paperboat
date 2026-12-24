package edgehttp

import (
	"maps"
	"slices"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// AccessChanges tells the open connections of a route that who may open it changed, so each asks the server at once
// whether it may stay. They also ask on their own clock (admission.RevocationInterval): that is what ends one whose notice
// was lost. The zero value is ready.
type AccessChanges struct {
	mu     sync.Mutex
	count  uint64 // of Changed calls
	routes map[string]map[chan struct{}]struct{}
}

// seen counts the changes so far: an answer asked for before a change and used after it is asked again.
func (a *AccessChanges) seen() uint64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.count
}

// watch returns a route's notices until stop. A nil AccessChanges never sends one.
func (a *AccessChanges) watch(routeID string) (notices <-chan struct{}, stop func()) {
	if a == nil {
		return nil, func() {}
	}
	notice := make(chan struct{}, 1)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.routes == nil {
		a.routes = map[string]map[chan struct{}]struct{}{}
	}
	if a.routes[routeID] == nil {
		a.routes[routeID] = map[chan struct{}]struct{}{}
	}
	a.routes[routeID][notice] = struct{}{}
	return notice, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.routes[routeID], notice)
		if len(a.routes[routeID]) == 0 {
			delete(a.routes, routeID)
		}
	}
}

// Changed notifies the open connections of these routes, or of every route.
func (a *AccessChanges) Changed(routeIDs []string, everything bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count++
	if everything {
		routeIDs = slices.Collect(maps.Keys(a.routes))
	}
	for _, id := range routeIDs {
		for notice := range a.routes[id] {
			select {
			case notice <- struct{}{}:
			default: // one is already waiting
			}
		}
	}
}

// ForgetAnswers drops the kept answers of these routes, or all of them. It comes after Changes.Changed: a request that puts its
// answer after this one looked sees that change and drops the answer itself. Without browser access there are none.
func (b *BrowserAccess) ForgetAnswers(routeIDs []string, everything bool) {
	if b == nil {
		return
	}
	b.keyAnswers.DropWhere(func(d connectorprotocol.IngressDecision) bool {
		return everything || slices.Contains(routeIDs, d.Binding.RouteID)
	})
}
