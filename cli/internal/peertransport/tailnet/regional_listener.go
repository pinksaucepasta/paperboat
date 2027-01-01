package tailnet

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// prepareListener establishes the initial rendezvous connections. A listener cannot receive a dial on another
// authorized relay until it has connected there; relying on the periodic recovery sweep for this would make the
// first dial take 5 s. Once connected, the engine owns carrier lifetime and reconnect backoff. A listener that
// connected to no relay (restored before its relays were known, or every relay silent) has no relay presence and
// no STUN endpoint, and nothing else would retry it: it becomes recovery demand, swept with per-relay backoff
// until a relay connects.
func (r *regionalRecovery) prepareListener(lifetime context.Context) {
	nodes, _, _, _ := r.snapshot()
	if len(nodes) > regionalShortlist {
		nodes = nodes[:regionalShortlist]
	}
	ctx, cancel := context.WithTimeout(lifetime, regionalProbeTimeout)
	defer cancel()
	var workers sync.WaitGroup
	var prepared atomic.Bool
	for _, node := range nodes {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if r.engine.PrepareRelay(ctx, regionalID(node.NodeID)) == nil {
				prepared.Store(true)
			}
		}()
	}
	workers.Wait()
	if !prepared.Load() && lifetime.Err() == nil && r.repair.CompareAndSwap(false, true) {
		r.poke()
	}
}

// keptRelayInterval is how soon a listener connects to a relay it is asked to keep. The engine closes the
// connection to any relay but the one it chose itself after a minute without a packet; the ping of keptRelayPing prevents
// that.
const (
	keptRelayInterval = 10 * time.Second
	keptRelayPing     = 30 * time.Second
)

// keepRelays holds the connections to the relays where peers look for this machine: its home (SteerHome moves it, which the
// engine's own choice does not follow) and those of teams' logins (RegionalNode.Keep).
func (r *regionalRecovery) keepRelays(lifetime context.Context) {
	tick := time.NewTicker(keptRelayInterval)
	defer tick.Stop()
	pinged := map[string]time.Time{}
	for {
		nodes, _, _, _ := r.snapshot()
		home := r.authority.HomeRelay().NodeID
		if i := slices.IndexFunc(nodes, func(n RegionalNode) bool { return n.NodeID == home }); i > 0 {
			nodes[0], nodes[i] = nodes[i], nodes[0] // first: a silent relay takes its whole timeout
		}
		for _, node := range nodes {
			if !node.Keep && node.NodeID != home {
				continue
			}
			// A network change ends connections, and the engine brings back only its own choice.
			if time.Since(pinged[node.NodeID]) < keptRelayPing && r.engine.RelayTransport(regionalID(node.NodeID)) != "" {
				continue
			}
			ctx, cancel := context.WithTimeout(lifetime, regionalProbeTimeout)
			if r.engine.PrepareRelay(ctx, regionalID(node.NodeID)) == nil {
				pinged[node.NodeID] = time.Now()
			}
			cancel()
		}
		select {
		case <-lifetime.Done():
			return
		case <-tick.C:
		}
	}
}
