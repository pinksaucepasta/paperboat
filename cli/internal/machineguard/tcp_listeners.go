package machineguard

import (
	"context"
	"errors"
	"slices"
	"strconv"
)

// macOS 27 shows a process that descends from an app without network privacy access only its own sockets, so the
// daemon cannot list other users' listeners itself. The root guard is not filtered and answers "tcp_listeners" with
// the port, family and whether another user owns it, nothing else.
const maxTCPListeners = 1024

// TCPListener is one loopback or wildcard listener as the asking user may see it.
type TCPListener struct {
	Port uint16 `json:"p"`
	IPv6 bool   `json:"6,omitempty"`
	// Other marks a listener the asking user does not own.
	Other bool `json:"o,omitempty"`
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
	g.listenersMu.Lock()
	defer g.listenersMu.Unlock()
	listeners, err := g.cfg.TCPListeners(ctx, uint32(owner))
	if err != nil {
		return nil, errors.New("machine guard could not list TCP listeners")
	}
	return boundTCPListeners(listeners), nil
}

func boundTCPListeners(listeners []TCPListener) []TCPListener {
	slices.SortStableFunc(listeners, func(a, b TCPListener) int {
		if a.Other != b.Other {
			if a.Other {
				return 1
			}
			return -1
		}
		return int(a.Port) - int(b.Port)
	})
	listeners = slices.Compact(listeners)
	return listeners[:min(len(listeners), maxTCPListeners)]
}
