// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package mesh

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/tailscale/wireguard-go/device"
	"go4.org/netipx"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/disco"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/net/dns"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/net/tsaddr"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/tailcfg/peercap"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/tsd"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/logger"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/netmap"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/nettype"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/util/mak"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/filter"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/filter/filtertype"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/magicsock"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/netstack"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/router"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/wgcfg"
)

// locoBackend owns the engine subsystems and admitted network map. It retains
// Tailcat's assembly pattern without a Tailscale control client.
type locoBackend struct {
	testOnlyPacketListener nettype.PacketListener
	peerRelayNodes         []*tailcfg.Node
	relayControlPeers      map[key.NodePublic]bool
	derpCarrierFactory     magicsock.DERPCarrierFactory
	sys                    tsd.System
	priv                   key.NodePrivate
	pub                    key.NodePublic
	addr                   netip.Addr
	addrPrefix             netip.Prefix
	ns                     *netstack.Impl
	dm                     *tailcfg.DERPMap
	homeDERP               tailcfg.DERPRegionID
	logf                   logger.Logf
	allowedPeers           map[key.NodePublic]netip.Addr
	// contacts are the allowed peers' direct contacts from the signed configuration (peer_contacts.go).
	contacts map[key.NodePublic]PeerContact
	// onLocalEndpoints is Server.OnLocalEndpoints.
	onLocalEndpoints func()
	policyMu         sync.Mutex // serializes policy replacement through machine synchronization
	// resetting is the peer whose WireGuard device state resetPeerSession is dropping; policyMu and mu held to set it.
	resetting    key.NodePublic
	nextClientID tailcfg.NodeID

	// discoPublic returns the node's disco public key, memoized to
	// avoid redoing the curve25519 derivation for every client that
	// joins.
	discoPublic  func() key.DiscoPublic
	discoPrivate key.DiscoPrivate

	// onDERPRecv is called for non-disco DERP packets before the
	// peer map lookup. Set before createEngine.
	onDERPRecv func(regionID tailcfg.DERPRegionID, src key.NodePublic, pkt []byte) bool

	mu      sync.Mutex
	clients map[key.NodePublic]*tailcfg.Node // for the server
	// replyRoutes is each admitted peer's reply route: the relay region it was last heard on or pinned to (setPeerRelayRegion),
	// kept apart from its home, the signed region in contacts (peer_contacts.go). Tailscale keeps the two apart too: a peer's
	// netmap HomeDERP is endpoint.derpAddr, a learned route is Conn.derpRoute, and neither replaces the other
	// (wgengine/magicsock/derp.go, endpoint.go updateFromNode). A route is preferred while fresh (replyRouteTTL), then the
	// peer is reached on its home again. A retired lease re-adds its peer and keeps the route, as magicsock keeps a derpRoute
	// across WireGuard resets (a test Mac 2026-11-05).
	replyRoutes map[key.NodePublic]*replyRoute
	// routeTTL overrides replyRouteTTL (tests).
	routeTTL time.Duration
	closed   bool
	// clientByAddr indexes clients by address for the per-packet peer lookup; it changes only
	// through setClientLocked and deleteClientLocked.
	clientByAddr map[netip.Addr]key.NodePublic
	nm           *netmap.NetworkMap
	eps          []netip.AddrPort // our current local UDP endpoints, sorted
	epsAsOf      time.Time        // AsOf of the engine status eps came from
	closeOnce    sync.Once
	// sessionStates is each peer's WireGuard session state as the device last reported it (createEngine); sessionMu
	// guards it alone, because the device reports under its own locks and the callback must not wait on b.mu.
	sessionMu     sync.Mutex
	sessionStates map[key.NodePublic]device.PeerSessionState
}

func (b *locoBackend) derpRegionID() tailcfg.DERPRegionID {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.derpRegionIDLocked()
}

// derpRegionIDLocked returns the selected local home region. b.mu must be held.
func (b *locoBackend) derpRegionIDLocked() tailcfg.DERPRegionID {
	if b.dm == nil {
		panic("no derp map")
	}
	if b.homeDERP != 0 && b.dm.Regions[b.homeDERP].CanServeDERP() {
		return b.homeDERP
	}
	for _, r := range b.dm.Regions {
		if r.CanServeDERP() {
			return r.RegionID
		}
	}
	return 0
}

func (b *locoBackend) peerDERPRegion(peer key.NodePublic) tailcfg.DERPRegionID {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.nm != nil {
		for _, n := range b.nm.Peers {
			if n.Key() == peer && n.HomeDERP() != 0 && b.dm.Regions[n.HomeDERP()].CanServeDERP() { // a withdrawn relay's region has no carrier
				return n.HomeDERP()
			}
		}
	}
	return b.derpRegionIDLocked()
}

func (b *locoBackend) Close() error {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed = true
		for peer := range b.replyRoutes {
			b.dropReplyRouteLocked(peer)
		}
		b.mu.Unlock()
		if b.ns != nil {
			b.ns.Close()
		}
		if e, ok := b.sys.Engine.GetOK(); ok {
			e.Close()
		}
		if m, ok := b.sys.NetMon.GetOK(); ok {
			m.Close()
		}
		if d, ok := b.sys.Dialer.GetOK(); ok {
			d.Close()
		}
		if bus, ok := b.sys.Bus.GetOK(); ok {
			bus.Close()
		}
	})
	return nil
}

func newLocoBackend(priv key.NodePrivate) *locoBackend {
	lb := &locoBackend{logf: logger.Discard, priv: priv, pub: priv.Public(), discoPrivate: discoPrivateForNode(priv)}
	lb.discoPublic = sync.OnceValue(func() key.DiscoPublic { return lb.discoPrivate.Public() })
	return lb
}

func (b *locoBackend) selfAllowedIPs() []netip.Prefix { return []netip.Prefix{b.addrPrefix} }

// peerConfig returns the WireGuard config for the peer with public key k.
// It is the engine's per-peer
// WireGuard config source (see [wgengine.Engine.SetPeerConfigFunc]).
func (b *locoBackend) peerConfig(k key.NodePublic) (_ wgcfg.PeerConfig, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, ok := b.clients[k]
	if !ok || k == b.resetting {
		return wgcfg.PeerConfig{}, false
	}
	return wgcfg.PeerConfig{AllowedIPs: n.AllowedIPs}, true
}

// resetPeerSession drops one admitted peer's WireGuard device state (keys, initiation history) and nothing else:
// peerConfig refuses the peer for the SyncDevicePeer call, which removes the device peer, and the next packet to it
// re-creates it lazily, which handshakes at once. Discovery state, paths and other peers stay.
func (b *locoBackend) resetPeerSession(k key.NodePublic) {
	b.policyMu.Lock()
	defer b.policyMu.Unlock()
	b.mu.Lock()
	b.resetting = k
	b.mu.Unlock()
	b.sys.Engine.Get().SyncDevicePeer(k)
	b.mu.Lock()
	b.resetting = key.NodePublic{}
	b.mu.Unlock()
}

// noteSessionState records a peer's WireGuard session state; the device calls it on every transition.
func (b *locoBackend) noteSessionState(peer key.NodePublic, state device.PeerSessionState) {
	b.sessionMu.Lock()
	defer b.sessionMu.Unlock()
	mak.Set(&b.sessionStates, peer, state)
}

func (b *locoBackend) sessionState(peer key.NodePublic) device.PeerSessionState {
	b.sessionMu.Lock()
	defer b.sessionMu.Unlock()
	return b.sessionStates[peer]
}

// forgetPeerPath drops magicsock's endpoint for a client that restarted with the same keys (the disco key derives from
// the node key, so it does not change): the direct address it held is dead, yet trusted for 6.5 s, and our handshake
// response would go to it alone. Removing and re-adding the peer starts discovery over and sends over DERP until a
// path is confirmed, as Tailscale does when a peer's disco key changes (magicsock endpoint.go updateFromNode ->
// changedActiveDiscoLocked, which also distrusts bestAddr).
func (b *locoBackend) forgetPeerPath(k key.NodePublic) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.clients[k]
	if n == nil {
		return
	}
	b.deleteClientLocked(k)
	b.updateServerMapLocked()
	b.setClientLocked(k, n)
	b.updateServerMapLocked()
}

// peerByIP returns the public key of the peer that outbound packets
// addressed to dst should be sent to (see
// [wgengine.Engine.SetPeerByIPPacketFunc]).
// It runs for every outbound packet, so it is one map lookup, not a scan of the clients.
func (b *locoBackend) peerByIP(dst netip.Addr) (_ key.NodePublic, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	k, ok := b.clientByAddr[dst]
	return k, ok
}

// setClientLocked records an admitted client and indexes its addresses; b.mu must be held.
func (b *locoBackend) setClientLocked(k key.NodePublic, n *tailcfg.Node) {
	b.deleteClientLocked(k)
	mak.Set(&b.clients, k, n)
	for _, p := range n.Addresses {
		mak.Set(&b.clientByAddr, p.Addr(), k)
	}
}

// deleteClientLocked removes a client and its address index entries; b.mu must be held.
func (b *locoBackend) deleteClientLocked(k key.NodePublic) {
	if n := b.clients[k]; n != nil {
		for _, p := range n.Addresses {
			if b.clientByAddr[p.Addr()] == k {
				delete(b.clientByAddr, p.Addr())
			}
		}
	}
	delete(b.clients, k)
}

// peerForIP is the [wgengine.Engine.SetPeerForIPFunc] callback,
// mapping a tailcat IPv6 address to its node in the network map. The
// engine uses it to find the peer for [wgengine.Engine.Ping].
func (b *locoBackend) peerForIP(ip netip.Addr) (_ wgengine.PeerForIP, ok bool) {
	var zero wgengine.PeerForIP
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.nm == nil {
		return zero, false
	}
	if nodeHasAddr(b.nm.SelfNode, ip) {
		return wgengine.PeerForIP{Node: b.nm.SelfNode, IsSelf: true}, true
	}
	for _, p := range b.nm.Peers {
		if nodeHasAddr(p, ip) {
			return wgengine.PeerForIP{Node: p}, true
		}
	}
	return zero, false
}

// onEngineStatus is the wgengine status callback. It watches for
// changes to our magicsock UDP endpoints (learned via STUN and from
// local interfaces) and advertises them to all current peers. Tailcat
// has no control plane distributing endpoints, and magicsock never
// attempts a direct path to a peer with no known endpoints, so these
// advertisements are what make direct connections possible at all.
func (b *locoBackend) onEngineStatus(st *wgengine.Status, err error) {
	if err != nil || st == nil {
		return
	}
	var eps []netip.AddrPort
	for _, ep := range st.LocalAddrs {
		eps = append(eps, ep.Addr)
	}
	slices.SortFunc(eps, func(a, b netip.AddrPort) int { return a.Compare(b) })
	eps = slices.Compact(eps)
	b.mu.Lock()
	// Concurrent RequestStatus calls can deliver an older snapshot last; an
	// empty one then erased the endpoints until magicsock's 20-26 s re-STUN.
	// Drop it, as Tailscale does (ipn/ipnlocal/local.go setWgengineStatus).
	if st.AsOf.Before(b.epsAsOf) {
		b.mu.Unlock()
		return
	}
	b.epsAsOf = st.AsOf
	changed := !slices.Equal(eps, b.eps)
	if changed {
		b.eps = eps
	}
	b.mu.Unlock()
	if changed {
		// getStatus stamps AsOf after reading the endpoints, so a slow older read
		// can still arrive last (measured: 0 endpoints applied after 4). Read once
		// more per change; it starts after the stale apply, so it converges.
		go func() {
			if e, ok := b.sys.Engine.GetOK(); ok {
				e.RequestStatus()
			}
		}()
	}
	if changed && len(eps) > 0 {
		go b.advertiseEndpoints()
	}
	if changed && b.onLocalEndpoints != nil {
		go b.onLocalEndpoints()
	}
}

// advertiseEndpoints sends our current UDP endpoints to every known
// peer in a disco CallMeMaybe message over DERP, the same message the
// control plane flow uses in regular Tailscale. The peer's magicsock
// reacts by disco-pinging those endpoints, which both teaches it a
// direct path to us and teaches us its address from the pings we
// receive back. It's called whenever our endpoints change and when a
// peer first completes the meow handshake, and is idempotent.
func (b *locoBackend) advertiseEndpoints() { b.advertiseEndpointsTo(key.NodePublic{}) }

// advertiseEndpointsTo sends our endpoints to one peer, or to every peer when only is zero. A peer
// starting discovery (its meow and our acknowledgment) needs them alone: advertising to every peer on
// each meow made bringing up N peers cost O(N²) sealed messages.
func (b *locoBackend) advertiseEndpointsTo(only key.NodePublic) {
	if runtime.GOOS == "js" {
		// In browsers this does nothing: js/wasm has no UDP, so
		// peers disco-pinging whatever endpoints magicsock reports
		// could never reach us. Direct browser connections would
		// need WebRTC; see
		// https://github.com/tailscale/tailcat/issues/4.
		return
	}
	b.mu.Lock()
	eps := slices.Clone(b.eps)
	var peers []tailcfg.NodeView
	if b.nm != nil {
		peers = b.nm.Peers
	}
	targets := endpointTargets(peers, only, b.derpRegionIDLocked())
	b.mu.Unlock()
	if len(eps) == 0 || len(targets) == 0 {
		return
	}
	payload := (&disco.CallMeMaybe{MyNumber: eps}).AppendMarshal(nil)
	discoPriv := b.discoPrivate
	mc := b.sys.MagicSock.Get()
	for _, p := range targets {
		// Frame and seal the message the same way magicsock's
		// sendDiscoMessage does, so the peer's stock magicsock
		// processes it natively. Use that peer's current rendezvous after
		// regional promotion, as the meow handshake does.
		pkt := make([]byte, 0, 512)
		pkt = append(pkt, disco.Magic...)
		pkt = b.discoPublic().AppendTo(pkt)
		pkt = append(pkt, discoPriv.Shared(p.disco).Seal(payload)...)
		if _, err := mc.SendDERPPacketTo(p.key, p.region, pkt); err != nil {
			b.logf("advertiseEndpoints to %v: %v", p.key.ShortString(), err)
		}
	}
}

type endpointTarget struct {
	key    key.NodePublic
	disco  key.DiscoPublic
	region tailcfg.DERPRegionID
}

// endpointTargets lists the peers to advertise endpoints to (only that peer when only is set) with each
// peer's rendezvous: its home relay, or ours when it has none. One pass over the peers.
func endpointTargets(peers []tailcfg.NodeView, only key.NodePublic, fallback tailcfg.DERPRegionID) []endpointTarget {
	var targets []endpointTarget
	for _, p := range peers {
		if !only.IsZero() && p.Key() != only {
			continue
		}
		region := p.HomeDERP()
		if region == 0 {
			region = fallback
		}
		targets = append(targets, endpointTarget{key: p.Key(), disco: p.DiscoKey(), region: region})
	}
	return targets
}

// nodeHasAddr reports whether ip is one of n's tailcat addresses.
func nodeHasAddr(n tailcfg.NodeView, ip netip.Addr) bool {
	if !n.Valid() {
		return false
	}
	for _, pfx := range n.Addresses().All() {
		if pfx.Addr() == ip {
			return true
		}
	}
	return false
}

func (b *locoBackend) Start() error {
	if err := b.ns.Start(nil /* no LocalBackend */); err != nil {
		return fmt.Errorf("failed to start netstack: %w", err)
	}

	e := b.sys.Engine.Get()
	mc := b.sys.MagicSock.Get()
	b.logf("disco pub key: %v", mc.DiscoPublicKey())

	mc.SetPrivateKey(b.priv)
	mc.SetDERPMap(b.dm)

	derpRegion := b.derpRegionID()

	nm := &netmap.NetworkMap{
		NodeKey: b.pub,
	}
	nm.SelfNode = (&tailcfg.Node{
		ID:         1,
		StableID:   "1",
		Name:       "endpoint.paperboat.",
		User:       100,
		Key:        b.pub,
		DiscoKey:   mc.DiscoPublicKey(),
		Addresses:  []netip.Prefix{b.addrPrefix},
		AllowedIPs: b.selfAllowedIPs(),
		HomeDERP:   derpRegion,
		Cap:        tailcfg.CurrentCapabilityVersion,
	}).View()
	b.appendRelayNodes(nm)
	b.mu.Lock()
	b.nm = nm
	b.mu.Unlock()

	mc.SetNetworkMap(nm.SelfNode, nm.Peers)
	e.SetSelfNode(nm.SelfNode)
	b.sys.Netstack.Get().UpdateNetstackIPs(nm)
	mc.SetNetworkUp(true)
	b.logf("NetworkMap: %v", logger.AsJSON(nm))

	// Install the live per-peer config sources. WireGuard peers are
	// created lazily from these as traffic arrives; there is no
	// peer list in wgcfg.Config anymore.
	e.SetPeerConfigFunc(b.peerConfig)
	e.SetPeerByIPPacketFunc(b.peerByIP)
	e.SetPeerForIPFunc(b.peerForIP)
	e.SetStatusCallback(b.onEngineStatus)
	// magicsock finds its endpoints as soon as it has a key, often before the callback above existed; that
	// status was dropped and, with no later change, the backend never learned its endpoints (nothing to
	// advertise or report; seen as "the engine found no local endpoint" in 2 of 10 runs). Ask once now.
	e.RequestStatus()

	wgConf := &wgcfg.Config{
		PrivateKey: b.priv,
		Addresses:  []netip.Prefix{b.addrPrefix},
	}
	routerConf := &router.Config{
		LocalAddrs: []netip.Prefix{b.addrPrefix},
	}
	dnsConf := &dns.Config{}
	if err := e.Reconfig(wgConf, routerConf, dnsConf); err != nil {
		return fmt.Errorf("e.Reconfig: %w", err)
	}
	b.sys.NetMon.Get().Start()

	return nil
}

// onMeow handles a MeowPing from the client with node key src and
// disco key discoPub, adding it as a WireGuard peer. It reports
// whether the client is allowed and configured, meaning a "meowed"
// acknowledgment may be sent.
func (b *locoBackend) onMeow(src key.NodePublic, discoPub key.DiscoPublic) bool {
	if src.IsZero() || discoPub.IsZero() {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logf("got meow from %v", src.String())
	if !b.allowedPeers[src].IsValid() {
		b.logf("ignoring meow from %v: not in allowedClients", src.String())
		diagnosticlog.TryInfo("native underlay session", "stage", "meow_not_admitted")
		return false
	}
	diagnosticlog.TryInfo("native underlay session", "stage", "meow_admitted")

	if n, ok := b.clients[src]; ok {
		// A node made from the signed contact before any meow carries the configured disco key; the meow
		// carries the live one.
		if n.DiscoKey != discoPub {
			updated := n.Clone()
			updated.DiscoKey = discoPub
			b.setClientLocked(src, updated)
			b.updateServerMapLocked()
		}
		return true
	}
	b.addClientLocked(src, discoPub, b.allowedPeers[src])
	b.updateServerMapLocked()

	// No engine reconfig needed: the WireGuard machine learns about the
	// new peer lazily via the config source installed with
	// SetPeerConfigFunc when the client's handshake arrives.

	return true
}

// setPeerRelayNodes copies only validated service nodes into discovery state.
// Relay identity does not grant WireGuard/application access: peerConfig and
// peerByIP continue to use the authorized server/client inventory exclusively.
func (b *locoBackend) setPeerRelayNodes(nodes []*tailcfg.Node) error {
	if len(nodes) > 32 {
		return errors.New("mesh: too many peer relay services")
	}
	keys := map[key.NodePublic]bool{}
	addresses := map[netip.Addr]bool{}
	copied := make([]*tailcfg.Node, 0, len(nodes))
	for i, n := range nodes {
		if n == nil || n.Key.IsZero() || n.DiscoKey.IsZero() || n.Key == b.pub || keys[n.Key] || n.HomeDERP == 0 || len(n.Addresses) != 1 || !n.Addresses[0].IsSingleIP() || !validAuthorityAddr(n.Addresses[0].Addr()) || n.Addresses[0].Addr() == b.addr || addresses[n.Addresses[0].Addr()] {
			return errors.New("mesh: invalid peer relay service")
		}
		keys[n.Key] = true
		addresses[n.Addresses[0].Addr()] = true
		relay := n.Clone()
		// Keep internal IDs disjoint from server=1 and incrementing learned clients.
		relay.ID = tailcfg.NodeID(1<<60 + i)
		relay.AllowedIPs = nil
		relay.Cap = tailcfg.CurrentCapabilityVersion
		copied = append(copied, relay)
	}
	b.peerRelayNodes = copied
	return nil
}

func (b *locoBackend) appendRelayNodes(nm *netmap.NetworkMap) {
	for _, relay := range b.peerRelayNodes {
		merged := false
		for index, existing := range nm.Peers {
			if existing.Key() != relay.Key {
				continue
			}
			node := existing.AsStruct().Clone()
			node.DiscoKey, node.HomeDERP = relay.DiscoKey, relay.HomeDERP
			if node.CapMap == nil {
				node.CapMap = make(tailcfg.NodeCapMap)
			}
			for capability, values := range relay.CapMap {
				node.CapMap[capability] = slices.Clone(values)
			}
			nm.Peers[index] = node.View()
			merged = true
			break
		}
		if merged {
			continue
		}
		nm.Peers = append(nm.Peers, relay.View())
	}
}

// setFilter installs packet and discovery capabilities together. Engine.SetFilter
// only updates the TUN packet filter; magicsock independently consumes RelayTarget
// capabilities when selecting relay servers and must receive the same snapshot.
func (b *locoBackend) setFilter(f *filter.Filter) {
	b.sys.Engine.Get().SetFilter(f)
	b.sys.MagicSock.Get().SetFilter(f)
}

func (b *locoBackend) relayFilterMatches() []filter.Match {
	matches := make([]filter.Match, 0, len(b.peerRelayNodes))
	for _, relay := range b.peerRelayNodes {
		matches = append(matches, filter.Match{Srcs: slices.Clone(relay.Addresses), Caps: []filtertype.CapMatch{{Dst: b.addrPrefix, Cap: peercap.RelayTarget}}})
	}
	return matches
}

// updateServerMapLocked publishes the admitted peer set; b.mu must be held.
func (b *locoBackend) updateServerMapLocked() {
	derpRegion := b.derpRegionIDLocked()
	nm := &netmap.NetworkMap{
		NodeKey: b.pub,
		SelfNode: (&tailcfg.Node{
			ID:         1,
			StableID:   "1",
			Name:       "endpoint.paperboat.",
			User:       100,
			Key:        b.pub,
			DiscoKey:   b.discoPublic(),
			Addresses:  []netip.Prefix{b.addrPrefix},
			AllowedIPs: b.selfAllowedIPs(),
			HomeDERP:   derpRegion,
			Cap:        tailcfg.CurrentCapabilityVersion,
		}).View(),
	}
	for _, n := range b.clients {
		nm.Peers = append(nm.Peers, n.View())
	}
	b.appendRelayNodes(nm)
	slices.SortFunc(nm.Peers, func(a, b tailcfg.NodeView) int {
		return cmp.Compare(a.ID(), b.ID())
	})
	b.nm = nm

	mc := b.sys.MagicSock.Get()
	mc.SetNetworkMap(nm.SelfNode, nm.Peers)
	b.sys.Netstack.Get().UpdateNetstackIPs(nm)

}

// tailcatULASet returns the allocated ULA range for packet-filter logging.
var tailcatULASet = sync.OnceValue(func() *netipx.IPSet {
	var b netipx.IPSetBuilder
	b.AddPrefix(tsaddr.TailscaleULARange())
	s, err := b.IPSet()
	if err != nil {
		panic(err)
	}
	return s
})
