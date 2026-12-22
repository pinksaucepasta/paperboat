package machineguard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// macOS 27 shows a process that descends from an app without network privacy access only its own sockets, so the
// daemon cannot list other users' listeners itself. The root guard is not filtered and answers "tcp_listeners" with
// the port, family and whether another user owns it, nothing else.
const maxTCPListeners = 1024

// TCPListener is one loopback or wildcard listener, or unconnected UDP socket, as the asking user may see it.
type TCPListener struct {
	Port uint16 `json:"p"`
	IPv6 bool   `json:"6,omitempty"`
	// Other marks a listener the asking user does not own.
	Other bool `json:"o,omitempty"`
	UDP   bool `json:"u,omitempty"`
}

// listTCP serves "tcp_listeners" for the peer's uid, one scan at a time, keeping the asking user's own listeners
// first when the answer is full.
func (g *guardServer) listTCP(ctx context.Context, uid string) ([]TCPListener, error) {
	if g.cfg.TCPListeners == nil {
		return nil, errors.New("this machine guard does not list TCP listeners")
	}
	owner, err := strconv.ParseUint(uid, 10, 32)
	if err != nil {
		return nil, errors.New("invalid machine guard caller")
	}
	release, err := g.startListing(ctx, uint32(owner))
	if err != nil {
		return nil, err
	}
	defer release()
	listeners, err := g.cfg.TCPListeners(ctx, uint32(owner))
	if err != nil {
		return nil, fmt.Errorf("machine guard could not list TCP listeners: %w", err)
	}
	return boundTCPListeners(listeners), nil
}

// startListing admits one scan per user, waiting or running, and runs one at a time; a request whose context ends
// stops waiting, so callers that retry never pile up on their connection slots.
func (g *guardServer) startListing(ctx context.Context, uid uint32) (func(), error) {
	g.listenersMu.Lock()
	defer g.listenersMu.Unlock()
	if g.listing[uid] {
		return nil, errors.New("machine guard is already listing TCP listeners for this user")
	}
	if g.listing == nil {
		g.listing, g.listingSlot = map[uint32]bool{}, make(chan struct{}, 1)
	}
	g.listing[uid] = true
	slot := g.listingSlot
	done := func() {
		g.listenersMu.Lock()
		defer g.listenersMu.Unlock()
		delete(g.listing, uid)
	}
	g.listenersMu.Unlock()
	defer g.listenersMu.Lock()
	select {
	case slot <- struct{}{}:
		return func() { <-slot; done() }, nil
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
}

func boundTCPListeners(listeners []TCPListener) []TCPListener {
	slices.SortStableFunc(listeners, func(a, b TCPListener) int {
		if a.Other != b.Other {
			if a.Other {
				return 1
			}
			return -1
		}
		if a.Port != b.Port {
			return int(a.Port) - int(b.Port)
		}
		if a.UDP != b.UDP {
			if a.UDP {
				return 1
			}
			return -1
		}
		if a.IPv6 != b.IPv6 {
			if a.IPv6 {
				return 1
			}
			return -1
		}
		return 0
	})
	listeners = slices.Compact(listeners)
	return listeners[:min(len(listeners), maxTCPListeners)]
}
