package mesh

import (
	"net/netip"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/tailscale/wireguard-go/device"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=direct-peer-contacts
	"tailscale.com/util/mak"
)

// During an update a machine's old and new worker run side by side under one key, each on its own UDP port, and the old one
// serves its open streams to the end. The signed contact names the newest worker's addresses at once. Installed, they sent
// the packets of the session with the old worker to one that has no keys for it. So new addresses wait here until the peer
// answers as another process (its start id) or a dial stays without any answer while no flow to the peer is open.

// heldContactWait is how long a dial goes unanswered before it uses the addresses held back. With a relay the peer answers as
// another process long before; without one this computer's own network may just be gone, and the old worker is alive. So an
// open flow keeps its addresses however long that lasts (Server.connected): a dial that reached the new worker right after
// waking up would take the session from the old one, and every stream open on it.
const heldContactWait = 3 * time.Second

// restartedContactWait is how long after a peer restarted new addresses are taken as the restarted process's own.
const restartedContactWait = time.Minute

// peerProcess is what this engine knows of the process a peer answers as.
type peerProcess struct {
	start     [meowNonceLen]byte // its start id
	restarted time.Time          // when it took the place of another one, until its own endpoints are installed
	held      []netip.AddrPort   // the endpoints of another process, not installed
}

// holdEndpointsLocked is the endpoints to install for peer when its contact changes from old to next: old while the process
// that has them is the one the peer answers as. One address in both is one process, on its port. b.mu must be held.
func (b *locoBackend) holdEndpointsLocked(peer key.NodePublic, old, next []netip.AddrPort) []netip.AddrPort {
	process, heard := b.peerProcesses[peer]
	if !heard {
		return next
	}
	shared := slices.ContainsFunc(next, func(a netip.AddrPort) bool { return slices.Contains(old, a) })
	switch {
	case shared:
		process.held = nil
	case len(old) == 0 || len(next) == 0 || time.Since(process.restarted) < restartedContactWait:
		process.held, process.restarted = nil, time.Time{}
	default:
		process.held, next = next, old
	}
	b.peerProcesses[peer] = process
	return next
}

// peerAnsweredAs records the start id peer answered or asked with. Another one than before: the old process is gone, or the
// relay found it silent, and the addresses held back are the peer's.
func (b *locoBackend) peerAnsweredAs(peer key.NodePublic, start [meowNonceLen]byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	process, heard := b.peerProcesses[peer]
	if heard && process.start == start || start == ([meowNonceLen]byte{}) {
		return
	}
	if process.start = start; heard {
		process.restarted = time.Now()
	}
	mak.Set(&b.peerProcesses, peer, process)
	b.installHeldLocked(peer)
}

// installHeld installs the endpoints held back for peer, if any.
func (b *locoBackend) installHeld(peer key.NodePublic) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.installHeldLocked(peer)
}

func (b *locoBackend) installHeldLocked(peer key.NodePublic) {
	process, contact := b.peerProcesses[peer], b.contacts[peer]
	if process.held == nil {
		return
	}
	contact.Endpoints = process.held
	b.contacts[peer] = contact
	process.held, process.restarted = nil, time.Time{}
	b.peerProcesses[peer] = process
	if n := b.clients[peer]; n != nil {
		n = n.Clone()
		n.Endpoints = slices.Clone(contact.Endpoints)
		b.setClientLocked(peer, n)
		b.updateServerMapLocked()
	}
}

// leaveOldProcess lets go of the process a peer answered as before a dial to it, when a newer one's addresses are held back and no
// flow is open: during an update a computer moves to the new worker once its own last stream has ended, not when the old worker
// exits. Everything learned of the old one is dropped, its direct path too, for it still answers there. The question that follows
// carries another start id: to the relay this is a process that has a session with nobody, and it asks the newest worker.
func (s *Server) leaveOldProcess(peer key.NodePublic) {
	s.flowsMu.Lock()
	open := s.flows[peer] != nil
	s.flowsMu.Unlock()
	s.lb.mu.Lock()
	held := s.lb.peerProcesses[peer].held != nil
	s.lb.mu.Unlock()
	if open || !held {
		return
	}
	diagnosticlog.TryInfo("native underlay session", "stage", "old_process_left")
	s.lb.installHeld(peer)
	s.InvalidateAuthorizedPeer(peer)
	s.peerReadyMu.Lock()
	defer s.peerReadyMu.Unlock()
	delete(s.peerStarts, peer)
	if s.left == nil {
		s.left = make(map[key.NodePublic]byte)
	}
	s.left[peer]++
}

// askingStart is the start id a question to peer carries.
func (s *Server) askingStart(peer key.NodePublic) [meowNonceLen]byte {
	s.peerReadyMu.Lock()
	defer s.peerReadyMu.Unlock()
	start := s.startID
	start[meowNonceLen-1] += s.left[peer]
	return start
}

// ClaimSessions tells the relay of region, on a connection just made, which peers have their session with this process: it
// answers a question nobody asked, which only the relay reads (relay/derpquic/dupset.go). The relay sends a peer to the newest
// worker otherwise, and a session on a direct route shows it nothing else. Again a little later: a peer may be reconnecting too.
// The one to itself says which process this is: the peers of its connection before, idle ones too, come along.
func (s *Server) ClaimSessions(region tailcfg.DERPRegionID) {
	if s.lb == nil || !s.startBackground() {
		return
	}
	defer s.background.Done()
	s.flowsMu.Lock()
	s.relayConnected = time.Now()
	s.flowsMu.Unlock()
	mc, claim := s.lb.sys.MagicSock.Get(), EncodeMeowed([meowNonceLen]byte{}, s.startID)
	for _, wait := range []time.Duration{0, 5 * time.Second, 25 * time.Second} {
		select {
		case <-s.closingContext().Done():
			return
		case <-time.After(wait):
		}
		_ = mc.SendDERPPacketToRegion(s.Key.Public(), region, claim)
		for _, peer := range s.lb.establishedPeers() {
			_, _ = mc.SendDERPPacketTo(peer, region, claim)
		}
	}
}

func (b *locoBackend) establishedPeers() (peers []key.NodePublic) {
	b.sessionMu.Lock()
	defer b.sessionMu.Unlock()
	for peer, state := range b.sessionStates {
		if state == device.PeerSessionEstablished {
			peers = append(peers, peer)
		}
	}
	return peers
}
