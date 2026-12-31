package mesh

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"tailscale.com/ipn/ipnstate"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"tailscale.com/types/key"
)

// ErrPeerUnreachable is a dial that found neither a direct address nor a relay for the peer.
var ErrPeerUnreachable = errors.New("mesh: peer is reachable neither directly nor through a relay")

// PeerContact is what the signed peer configuration says about reaching a peer directly: its disco key and
// its own candidate UDP addresses (PLAN 3b "Direct paths without a relay").
type PeerContact struct {
	Disco     key.DiscoPublic
	Endpoints []netip.AddrPort
	// Home is the relay region the peer reported it is homed on (0: not reported). As magicsock installs a
	// peer's HomeDERP from the control plane (wgengine/magicsock/endpoint.go updateFromNode), a new value
	// replaces the reply route this engine remembered (replyRoutes), so a peer that restarted on the other relay is
	// reached there. Only a renewal changes it: answers and pings set reply routes, never the home.
	Home tailcfg.DERPRegionID
}

// maxPeerContactEndpoints matches the signed configuration's bound.
const maxPeerContactEndpoints = 8

// backgroundMeow bounds the relay handshake that still runs for a peer reached directly, so a peer that does
// not know our endpoints yet still learns that we may connect.
const backgroundMeow = 30 * time.Second

// SetPeerContacts installs every signed peer before accepting traffic, including
// peers without advertised endpoints. Discovery supplies paths, not admission.
func (s *Server) SetPeerContacts(contacts map[key.NodePublic]PeerContact) error {
	for k, c := range contacts {
		if k.IsZero() || c.Disco.IsZero() || len(c.Endpoints) > maxPeerContactEndpoints {
			return errors.New("mesh: invalid peer contact")
		}
	}
	if s.lb == nil {
		s.PeerContacts = maps.Clone(contacts)
		return nil
	}
	b := s.lb
	b.policyMu.Lock()
	defer b.policyMu.Unlock()
	// New endpoints update a peer in place and keep its WireGuard session, as magicsock's updateFromNode does: a
	// restart is told by the start id its handshake answer carries (resetRestartedPeer, forgetPeerPath). A restarted
	// peer's new endpoints arrive after its first handshake, and dropping the session then lost that handshake for
	// wireguard-go's 5 s RekeyTimeout (golden G-47 2026-12-17: exec after a daemon restart or reboot missed 5 s).
	// An idle answered handshake with a moved peer is asked again in full, so the next dial waits for the answer that
	// tells a restart (awaitRelayOrDirect's hold) instead of a direct pong; a handshake a dial waits on stays.
	b.mu.Lock()
	var moved []key.NodePublic
	for k, n := range b.clients {
		if next := contacts[k].Endpoints; !slices.Equal(n.Endpoints, next) && !slices.Equal(b.peerProcesses[k].held, next) {
			moved = append(moved, k)
		}
	}
	b.mu.Unlock()
	s.peerReadyMu.Lock()
	for _, k := range moved {
		if w := s.peerReady[k]; w != nil && w.claimed && w.probeWaiters == 0 {
			delete(s.peerReady, k)
		}
	}
	s.peerReadyMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	next := make(map[key.NodePublic]PeerContact, len(contacts))
	previous := b.contacts
	for k, c := range contacts {
		c.Endpoints = b.holdEndpointsLocked(k, previous[k].Endpoints, slices.Clone(c.Endpoints))
		next[k] = c
	}
	maps.DeleteFunc(b.peerProcesses, func(k key.NodePublic, _ peerProcess) bool { _, ok := next[k]; return !ok })
	b.contacts = next // addClientLocked reads the new endpoints from here
	changed := false
	for k, c := range next {
		if c.Home != 0 && c.Home != previous[k].Home {
			if previous[k].Home != 0 {
				s.homeMoved(k)
			}
			b.dropReplyRouteLocked(k) // a new home is newer than any route heard before it (magicsock updateFromNode); no home is no news
		}
		addr, allowed := b.allowedPeers[k]
		if !allowed {
			continue
		}
		n := b.clients[k]
		if n == nil {
			b.addClientLocked(k, c.Disco, addr)
			changed = true
		} else if region := b.peerRegionLocked(k); n.DiscoKey != c.Disco || !slices.Equal(n.Endpoints, c.Endpoints) || n.HomeDERP != region {
			// Update a live peer in place, as magicsock's updateFromNode does.
			updated := n.Clone()
			updated.DiscoKey = c.Disco
			updated.Endpoints = slices.Clone(c.Endpoints)
			updated.HomeDERP = region
			b.setClientLocked(k, updated)
			changed = true
		}
	}
	if changed {
		b.updateServerMapLocked()
	}
	return nil
}

// addClientLocked adds the netmap node of an allowed peer with the endpoints its contact names; b.mu held.
func (b *locoBackend) addClientLocked(k key.NodePublic, disco key.DiscoPublic, addr netip.Addr) {
	if b.nextClientID < 2 {
		b.nextClientID = 2
	}
	id := b.nextClientID
	b.nextClientID++
	home := b.peerRegionLocked(k)
	b.setClientLocked(k, &tailcfg.Node{
		ID:         id,
		StableID:   tailcfg.StableNodeID(fmt.Sprint(id)),
		Name:       fmt.Sprintf("peer%d.paperboat.", id),
		User:       100,
		Key:        k,
		DiscoKey:   disco,
		Addresses:  []netip.Prefix{pfxOf(addr)},
		AllowedIPs: []netip.Prefix{pfxOf(addr)},
		Endpoints:  slices.Clone(b.contacts[k].Endpoints),
		HomeDERP:   home,
		Cap:        tailcfg.CurrentCapabilityVersion,
		Hostinfo:   (&tailcfg.Hostinfo{}).View(), // magicsock's debug page reads every peer's (peerDebugName)
	})
}

// directContact reports whether the signed configuration gave peer's endpoints.
func (b *locoBackend) directContact(peer key.NodePublic) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.contacts[peer].Endpoints) > 0
}

// LocalEndpoints are this engine's own candidate UDP addresses, the ones it advertises.
func (s *Server) LocalEndpoints() []netip.AddrPort {
	if s.lb == nil {
		return nil
	}
	s.lb.mu.Lock()
	defer s.lb.mu.Unlock()
	return slices.Clone(s.lb.eps)
}

// awaitRelayOrDirect readies a peer whose endpoints the signed configuration gives: it returns as soon as the
// relay handshake is acknowledged (the relay carries traffic while no direct path is proven, as in Tailscale) or
// a disco ping to the endpoints is answered (a direct path is proven), whichever comes first. Returning after an
// unanswered ping left two machines behind one NAT, whose signed endpoints could not reach each other, without
// the relay: every attempt idled out (support_25a0e3be). With no usable relay the ping alone decides.
//
// A new handshake (none answered yet in this engine) is not released by a direct answer alone until the relay
// handshake is acknowledged or newHandshakeHold passes: a disco answer does not show the peer's WireGuard side is
// ready for us (a test VM q3: after a target restart the direct answer came in 4 ms, the flow's first initiation was
// lost, and wireguard-go allows the next one only 5 s later, so QUIC's 1 s handshake failed; held until the
// acknowledgment, 30 of 30 got through). The hold runs from when the handshake has left, not from the direct answer:
// right after a daemon restart the relay connect took 650 ms, so a hold from the answer ran out before the peer could
// have heard us, and the first initiation was lost in 54 of 60 restarts (P-15). A connect in progress is bounded by
// relayConnectTimeout, so the hold starts at the latest then.
func (s *Server) awaitRelayOrDirect(ctx context.Context, peer key.NodePublic) error {
	s.peerReadyMu.Lock()
	answered := s.peerReady[peer] != nil && s.peerReady[peer].claimed
	s.peerReadyMu.Unlock()
	relay := make(chan error, 1)
	// The handshake outlives the dial (bounded), but not the Server: Close cancels it.
	if !s.startBackground() {
		return net.ErrClosed
	}
	meowCtx, stopMeow := context.WithTimeout(s.closingContext(), backgroundMeow)
	left := make(chan struct{})
	go func() {
		defer s.background.Done()
		defer stopMeow()
		// keeps running, bounded, after a direct answer: the peer learns we may connect
		relay <- s.awaitMeow(meowCtx, peer, func() { close(left) })
	}()
	sent := (<-chan struct{})(left)
	sendBound := time.NewTimer(relayConnectTimeout)
	defer sendBound.Stop()
	unanswered := time.NewTimer(heldContactWait)
	defer unanswered.Stop()
	direct := s.pingDirect(ctx, peer)
	directAnswered := false
	var hold <-chan time.Time // runs once a direct answer is waiting for a new handshake's acknowledgment
	startHold := func() {
		if directAnswered && sent == nil && hold == nil {
			hold = time.After(newHandshakeHold)
		}
	}
	for {
		select {
		case err := <-relay:
			if err == nil {
				diagnosticlog.TryInfo("native underlay session", "stage", "ready_by_relay")
				return nil
			}
			relay = nil // the relay handshake ended without an answer; only a direct answer is left
			if directAnswered {
				diagnosticlog.TryInfo("native underlay session", "stage", "ready_by_direct")
				return nil
			}
		case <-direct:
			direct = nil
			if answered || relay == nil {
				diagnosticlog.TryInfo("native underlay session", "stage", "ready_by_direct")
				return nil
			}
			directAnswered = true
			startHold()
			continue
		case <-sent:
			sent = nil
			startHold()
			continue
		case <-sendBound.C:
			sent = nil
			startHold()
			continue
		case <-unanswered.C:
			if s.connected(peer) {
				unanswered.Reset(time.Second) // silence may be this computer's own network
			} else if !directAnswered {
				s.lb.installHeld(peer)
			}
			continue
		case <-hold:
			diagnosticlog.TryInfo("native underlay session", "stage", "ready_by_direct")
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
		if relay == nil && direct == nil {
			return ErrPeerUnreachable
		}
	}
}

// pingDirect disco-pings peer at its signed endpoints and returns a channel closed when one answers.
func (s *Server) pingDirect(ctx context.Context, peer key.NodePublic) <-chan struct{} {
	answered := make(chan struct{})
	s.lb.mu.Lock()
	addr, ok := s.lb.allowedPeers[peer]
	s.lb.mu.Unlock()
	if !ok {
		return nil
	}
	var once sync.Once
	// A lost or early ping (the peer has not installed our contact yet) is retried with backoff until one answers or
	// ctx ends, as magicsock re-pings unconfirmed endpoints (tailscale wgengine/magicsock/endpoint.go sendDiscoPingsLocked).
	go func() {
		for wait := directPingFirstRetry; ; wait = min(2*wait, directPingMaxRetry) {
			diagnosticlog.TryInfo("native underlay session", "stage", "direct_ping_sent")
			s.lb.sys.Engine.Get().Ping(addr, tailcfg.PingDisco, 0, func(r *ipnstate.PingResult) {
				if r != nil && r.Err == "" {
					once.Do(func() { close(answered) })
				}
			})
			select {
			case <-answered:
				return
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
	return answered
}

const directPingFirstRetry, directPingMaxRetry = 250 * time.Millisecond, 2 * time.Second

// newHandshakeHold bounds how long a direct answer waits for a new handshake's relay acknowledgment, leaving most
// of QUIC's 1 s handshake budget.
const newHandshakeHold = 500 * time.Millisecond

// replyRouteTTL is how long a reply route is preferred to the peer's signed home. Tailscale's derpRoute has no expiry (it is
// only a fallback there); here a route may come from a peer pinging us on a relay it cannot be reached through otherwise,
// so it holds while the peer keeps showing it (each ping, answer or pin renews it) and not past a signed home that says better.
const replyRouteTTL = 5 * time.Minute

// replyRoute is a peer's reply route (replyRoutes).
type replyRoute struct {
	region tailcfg.DERPRegionID
	at     time.Time
	timer  *time.Timer
}

func (b *locoBackend) routeTTLValue() time.Duration {
	if b.routeTTL > 0 {
		return b.routeTTL
	}
	return replyRouteTTL
}

// peerRegionLocked is the relay region peer is reached on: its fresh reply route; else its signed home, if this engine
// has that relay (a decommissioned relay's region is never reinstalled); else its last reply route, however old, as
// magicsock falls back to a learned derpRoute when the home is unknown (derp.go fallbackDERPRegionForPeer); else this
// engine's own home. b.mu must be held.
func (b *locoBackend) peerRegionLocked(peer key.NodePublic) tailcfg.DERPRegionID {
	route := b.replyRoutes[peer]
	if route != nil && !b.dm.Regions[route.region].CanServeDERP() {
		route = nil
	}
	if route != nil && time.Since(route.at) < b.routeTTLValue() {
		return route.region
	}
	if home := b.contacts[peer].Home; b.dm.Regions[home].CanServeDERP() {
		return home
	}
	if route != nil {
		return route.region
	}
	return b.derpRegionIDLocked()
}

// syncClientRegionLocked points peer's netmap node, which is what magicsock sends by, at peerRegionLocked and reports
// whether it moved; the caller republishes the map. b.mu must be held.
func (b *locoBackend) syncClientRegionLocked(peer key.NodePublic) bool {
	n := b.clients[peer]
	if n == nil {
		return false
	}
	region := b.peerRegionLocked(peer)
	if n.HomeDERP == region {
		return false
	}
	n = n.Clone()
	n.HomeDERP = region
	b.setClientLocked(peer, n)
	return true
}

// heardOn renews peer's reply route when a packet from peer arrives on the route's region: the route is fresh for as long as
// the peer keeps using it, as magicsock sets a derpRoute from the region a peer was heard on (derp.go runDerpReader). Without it
// a flow that only works through the route would fall back to the signed home five minutes after its handshake. Called per DERP
// packet (onDERPRecv): one b.mu hold and a map lookup, like peerByIP, and a write only once a quarter of the TTL has passed. A
// route that had run out is made fresh again with its timer and its netmap node, which expiry had moved to the home.
func (b *locoBackend) heardOn(peer key.NodePublic, region tailcfg.DERPRegionID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	route := b.replyRoutes[peer]
	if route == nil || route.region != region || !b.dm.Regions[region].CanServeDERP() {
		return
	}
	ttl, age := b.routeTTLValue(), time.Since(route.at)
	if age < ttl/4 {
		return
	}
	route.at = time.Now()
	if age < ttl {
		return // its timer is pending and re-arms for the time left
	}
	if route.timer != nil {
		route.timer.Stop()
	}
	peerKey := peer
	route.timer = time.AfterFunc(ttl, func() { b.expireReplyRoute(peerKey, route) })
	if b.syncClientRegionLocked(peer) {
		b.updateServerMapLocked()
	}
}

// dropReplyRouteLocked forgets peer's reply route. b.mu must be held.
func (b *locoBackend) dropReplyRouteLocked(peer key.NodePublic) {
	if route := b.replyRoutes[peer]; route != nil && route.timer != nil {
		route.timer.Stop()
	}
	delete(b.replyRoutes, peer)
}

// leaveReplyRoute returns peer to its home at once.
func (b *locoBackend) leaveReplyRoute(peer key.NodePublic) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dropReplyRouteLocked(peer)
	if !b.closed && b.syncClientRegionLocked(peer) {
		b.updateServerMapLocked()
	}
}

// expireReplyRoute returns peer to its home when route, its reply route when the timer was set, ran out unrenewed.
func (b *locoBackend) expireReplyRoute(peer key.NodePublic, route *replyRoute) {
	b.policyMu.Lock()
	defer b.policyMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.replyRoutes[peer] != route {
		return
	}
	if left := b.routeTTLValue() - time.Since(route.at); left > 0 { // heard on it since: still fresh
		route.timer = time.AfterFunc(left, func() { b.expireReplyRoute(peer, route) })
		return
	}
	if b.syncClientRegionLocked(peer) {
		b.updateServerMapLocked()
	}
}
