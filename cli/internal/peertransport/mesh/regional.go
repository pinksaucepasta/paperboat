// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package mesh

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/net/netmon"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/util/mak"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/filter"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

const maxRelayRegions = 32

func cloneRelayRegions(regions []*tailcfg.DERPRegion) ([]*tailcfg.DERPRegion, error) {
	if len(regions) > maxRelayRegions {
		return nil, fmt.Errorf("mesh: relay regions must contain at most %d entries", maxRelayRegions)
	}
	seen := make(map[tailcfg.DERPRegionID]bool, len(regions))
	out := make([]*tailcfg.DERPRegion, len(regions))
	for i, region := range regions {
		if region == nil || region.RegionID < 1 || region.RegionID > 65535 || seen[region.RegionID] {
			return nil, errors.New("mesh: relay region IDs must be unique and in 1..65535")
		}
		seen[region.RegionID] = true
		out[i] = region.Clone()
	}
	return out, nil
}

func derpMapOf(regions []*tailcfg.DERPRegion) *tailcfg.DERPMap {
	dm := &tailcfg.DERPMap{Regions: make(map[tailcfg.DERPRegionID]*tailcfg.DERPRegion, len(regions))}
	for _, region := range regions {
		dm.Regions[region.RegionID] = region
	}
	return dm
}

// SetRelayRegions replaces the live relay inventory. The first entry is the
// selected home region; unchanged region carriers remain open.
func (s *Server) SetRelayRegions(regions []*tailcfg.DERPRegion) error {
	cloned, err := cloneRelayRegions(regions)
	if err != nil {
		return err
	}
	if s.lb != nil {
		s.lb.setRelayRegions(cloned)
	}
	s.relayRegions = cloned
	s.Region = nil
	if len(cloned) != 0 {
		s.Region = cloned[0]
	}
	return nil
}

func (b *locoBackend) setRelayRegions(regions []*tailcfg.DERPRegion) {
	b.policyMu.Lock()
	defer b.policyMu.Unlock()
	dm := derpMapOf(regions)
	b.mu.Lock()
	home := tailcfg.DERPRegionID(0)
	if len(regions) != 0 {
		home = regions[0].RegionID
	}
	if b.homeDERP == home && reflect.DeepEqual(b.dm, dm) {
		b.mu.Unlock()
		return
	}
	redefined := redefinedPinnedRegions(b.dm, dm, b.clients)
	b.dm = dm
	previousHome := b.homeDERP
	b.homeDERP = 0
	if len(regions) != 0 {
		b.homeDERP = regions[0].RegionID
	}
	for _, k := range slices.Collect(maps.Keys(b.clients)) { // a region this engine lost or gained changes where peers are reached
		b.syncClientRegionLocked(k)
	}
	b.updateServerMapLocked()
	homeMoved, report := b.homeDERP != previousHome, b.onLocalEndpoints
	b.mu.Unlock()
	if homeMoved && report != nil {
		go report() // peers learn the new home from the next renewal (HomeRegion)
	}
	ms := b.sys.MagicSock.Get()
	ms.SetDERPMap(dm)
	for _, id := range redefined {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), relayReconnectTimeout)
			defer cancel()
			_ = ms.PrepareDERP(ctx, id) // a failure leaves the region to magicsock's own reconnect
		}()
	}
}

// redefinedPinnedRegions lists the regions some peer is pinned to (setPeerRelayRegion) whose
// definition changes. Peers send to us through their pinned region, as Tailscale peers send to a home
// region, but magicsock closes a redefined region and brings back only its home, after a netcheck;
// until then a relay that moved has nowhere to deliver the pinned peers' packets.
func redefinedPinnedRegions(old, next *tailcfg.DERPMap, clients map[key.NodePublic]*tailcfg.Node) []tailcfg.DERPRegionID {
	var out []tailcfg.DERPRegionID
	for _, n := range clients {
		id := n.HomeDERP
		if old != nil && old.Regions[id] != nil && next.Regions[id] != nil && !reflect.DeepEqual(old.Regions[id], next.Regions[id]) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// relayReconnectTimeout matches one derpquic dial (its dial bound) plus the ping.
const relayReconnectTimeout = 10 * time.Second

// SetPeerRelayNodes atomically replaces discovery-only peer relay metadata.
func (s *Server) SetPeerRelayNodes(nodes []*tailcfg.Node) error {
	if s.lb == nil {
		s.PeerRelayNodes = nodes
		return nil
	}
	return s.lb.replacePeerRelayNodes(nodes, func() *filter.Filter { return s.buildFilterWithState(s.lb.sys.Engine.Get().GetFilter()) })
}

func (b *locoBackend) replacePeerRelayNodes(nodes []*tailcfg.Node, filterFor func() *filter.Filter) error {
	b.policyMu.Lock()
	defer b.policyMu.Unlock()
	b.mu.Lock()
	previous := b.peerRelayNodes
	if err := b.setPeerRelayNodes(nodes); err != nil {
		b.mu.Unlock()
		return err
	}
	if slices.EqualFunc(previous, b.peerRelayNodes, func(a, b *tailcfg.Node) bool { return a.Equal(b) }) {
		b.mu.Unlock()
		return nil
	}
	if b.nm != nil {
		kept := b.nm.Peers[:0]
		for _, p := range b.nm.Peers {
			if p.ID() < 1<<60 {
				kept = append(kept, p)
			}
		}
		b.nm.Peers = kept
		b.appendRelayNodes(b.nm)
		b.sys.MagicSock.Get().SetNetworkMap(b.nm.SelfNode, b.nm.Peers)
	}
	b.mu.Unlock()
	b.setFilter(filterFor())
	return nil
}

// EnsureRelayPeer admits an authority-listed peer using its authenticated
// discovery key. It does not bypass the existing admission policy.
func (s *Server) EnsureRelayPeer(peer key.NodePublic, disco key.DiscoPublic) error {
	if s.lb == nil {
		return errors.New("mesh: server is not started")
	}
	if !s.lb.onMeow(peer, disco) {
		return errors.New("mesh: peer is not admitted")
	}
	return nil
}

// OnNetworkChange calls f on every network change (interface, address or default route) the engine's monitor
// reports, until the returned function runs. A server that is not started reports none.
func (s *Server) OnNetworkChange(f func()) func() {
	if s.lb == nil {
		return func() {}
	}
	monitor, ok := s.lb.sys.NetMon.GetOK()
	if !ok {
		return func() {}
	}
	return monitor.RegisterChangeCallback(func(*netmon.ChangeDelta) { f() })
}

// LinkChanged tells the engine the device's network changed, as an app's connectivity callbacks see it. Its monitor
// reads the interfaces again now: on Android it has no route socket and otherwise polls every 10 minutes, waiting
// to be told (~/ref/tailscale net/netmon/polling.go:61-66; tailscale-android libtailscale/net.go:248-263), so until
// then the sockets and paths stay on the old network. A major change (another interface or addresses) rebinds the
// engine by itself (wgengine/userspace.go linkChange). replaced is set when the network itself is another one: then
// the sockets are rebound and the paths learned again even when the interface and addresses look the same, as
// tailscale-android does on a socket change (libtailscale/backend.go:307-313). It returns once the monitor has read
// the new state (Rebind drops relay connections on addresses that state no longer has), at most linkChangeWait.
func (s *Server) LinkChanged(replaced bool) {
	if s.lb == nil {
		return
	}
	monitor, ok := s.lb.sys.NetMon.GetOK()
	if !ok {
		return
	}
	read := make(chan bool, 1) // whether the change was major
	defer monitor.RegisterChangeCallback(func(delta *netmon.ChangeDelta) {
		select {
		case read <- delta.RebindLikelyRequired:
		default:
		}
	})()
	monitor.InjectEvent() // an injected event always reaches the callbacks
	major := false
	select {
	case major = <-read:
	case <-time.After(linkChangeWait):
	case <-s.closingContext().Done():
		return
	}
	if replaced && !major {
		magic := s.lb.sys.MagicSock.Get()
		magic.Rebind()
		magic.ReSTUN("network-replaced")
	}
}

// linkChangeWait bounds LinkChanged: the monitor reads events at most once a second (netmon.go debounce).
const linkChangeWait = 2 * time.Second

// PrepareRelay proves that the selected region's owned carrier can connect and ping.
func (s *Server) PrepareRelay(ctx context.Context, id tailcfg.DERPRegionID) error {
	if s.lb == nil {
		return errors.New("mesh: server is not started")
	}
	return s.lb.sys.MagicSock.Get().PrepareDERP(ctx, id)
}

func (s *Server) SetPeerRelayRegion(peer key.NodePublic, id tailcfg.DERPRegionID) error {
	if s.lb == nil {
		return errors.New("mesh: server is not started")
	}
	return s.lb.setPeerRelayRegion(peer, id)
}

// setPeerRelayRegion pins peer's reply route to region id: an answer's arrival region, the region a peer pinged us on, a
// recovery selection. It never changes the peer's home (its signed region, peer_contacts.go); sends take the route while it
// is fresh (replyRouteTTL) and the home after.
func (b *locoBackend) setPeerRelayRegion(peer key.NodePublic, id tailcfg.DERPRegionID) error {
	b.policyMu.Lock()
	defer b.policyMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errors.New("mesh: server is closed")
	}
	if !b.dm.Regions[id].CanServeDERP() {
		return errors.New("mesh: unknown relay region")
	}
	if b.clients[peer] == nil {
		return errors.New("mesh: peer is not admitted")
	}
	b.dropReplyRouteLocked(peer)
	route := &replyRoute{region: id, at: time.Now()}
	route.timer = time.AfterFunc(b.routeTTLValue(), func() { b.expireReplyRoute(peer, route) })
	mak.Set(&b.replyRoutes, peer, route)
	if b.syncClientRegionLocked(peer) {
		b.updateServerMapLocked()
	}
	return nil
}

// connectRelay readies this engine's carrier for region for a handshake: a live carrier is used as is, like
// upstream's sends over a live DERP connection; otherwise it connects and pings (magicsock PrepareDERP).
func (b *locoBackend) connectRelay(ctx context.Context, region tailcfg.DERPRegionID) error {
	ms := b.sys.MagicSock.Get()
	if ms.DERPConnected(region) {
		return nil
	}
	return ms.PrepareDERP(ctx, region)
}

// HomeRegion is the relay region this engine is homed on (0 before a relay is set).
func (s *Server) HomeRegion() tailcfg.DERPRegionID {
	if s.lb == nil {
		return 0
	}
	s.lb.mu.Lock()
	defer s.lb.mu.Unlock()
	if s.lb.dm == nil {
		return 0
	}
	return s.lb.derpRegionIDLocked()
}

// relayRegionIDs is every relay region this engine can send through.
func (b *locoBackend) relayRegionIDs() []tailcfg.DERPRegionID {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []tailcfg.DERPRegionID
	for id, r := range b.dm.Regions {
		if r.CanServeDERP() {
			ids = append(ids, id)
		}
	}
	return ids
}

func (b *locoBackend) relayPeerAdmitted(peer key.NodePublic) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.relayControlPeers[peer] {
		return true
	}
	for _, relay := range b.peerRelayNodes {
		if relay != nil && relay.Key == peer {
			return true
		}
	}
	return b.allowedPeers[peer].IsValid()
}

func (b *locoBackend) setRelayControlPeers(peers []key.NodePublic) error {
	if len(peers) > peernetwork.MaxEndpoints {
		return errors.New("mesh: too many relay control peers")
	}
	next := make(map[key.NodePublic]bool, len(peers))
	for _, peer := range peers {
		if peer.IsZero() || peer == b.pub || next[peer] {
			return errors.New("mesh: invalid relay control peer")
		}
		next[peer] = true
	}
	b.relayControlPeers = next
	return nil
}

func (s *Server) SetRelayControlPeers(peers []key.NodePublic) error {
	if s.lb == nil {
		s.RelayControlPeers = append([]key.NodePublic(nil), peers...)
		return nil
	}
	s.lb.mu.Lock()
	defer s.lb.mu.Unlock()
	return s.lb.setRelayControlPeers(peers)
}

func (s *Server) SendRelayControl(peer key.NodePublic, id tailcfg.DERPRegionID, payload []byte) error {
	if s.lb == nil {
		return errors.New("mesh: server is not started")
	}
	if !s.lb.relayPeerAdmitted(peer) {
		return errors.New("mesh: peer is not admitted")
	}
	return s.lb.sys.MagicSock.Get().SendDERPPacketToRegion(peer, id, payload)
}
