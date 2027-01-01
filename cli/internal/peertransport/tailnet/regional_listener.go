package tailnet

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// prepareListener establishes the initial rendezvous connections. A listener
// cannot receive a dial on another authorized relay until it has connected there;
// relying on the periodic recovery sweep for this made the first dial take 5 s.
// Once connected, magicsock owns the carrier lifetime and reconnect backoff.
// A listener that connected to no relay (restored before its relays were known, or every relay silent) has no
// relay presence and no STUN endpoint, and nothing else would retry it: it becomes recovery demand, swept with
// per-relay backoff until a relay connects (Tailscale keeps redialing its home DERP, wgengine/magicsock/derp.go).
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

// keptRelayInterval is how soon a listener connects to a relay it is asked to keep. magicsock closes the connection to any relay but the
// home after a minute without a packet (wgengine/magicsock/derp.go, derpInactiveCleanupTime); the ping of keptRelayPing prevents that.
const (
	keptRelayInterval = 10 * time.Second
	keptRelayPing     = 30 * time.Second
)

// keepRelays holds the connections to the relays where the logins of teams look for this machine (RegionalNode.Keep).
func (r *regionalRecovery) keepRelays(lifetime context.Context) {
	tick := time.NewTicker(keptRelayInterval)
	defer tick.Stop()
	pinged := map[string]time.Time{}
	for {
		nodes, _, _, _ := r.snapshot()
		for _, node := range nodes {
			if !node.Keep || time.Since(pinged[node.NodeID]) < keptRelayPing {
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
