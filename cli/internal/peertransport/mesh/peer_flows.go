package mesh

import (
	"net"
	"sync"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=open-flow-liveness
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=open-flow-liveness
	"tailscale.com/types/key"
)

// SessionHeld is how long a peer's WireGuard session stays with the process that has it after an open flow last received
// something. There is one session per peer: during an update two processes answer under its key, and a handshake with the
// other one ends every stream the first still serves. The relay hands a question to the newer one at once while the older
// one's relay connection is being replaced, so the answer alone does not say that the older one is gone. A live QUIC
// connection is heard every 3 s (its keepalive); the rest is for a relay connection made again.
const SessionHeld = 4 * time.Second

// sessionHeldElsewhere is SessionHeld for an answer that came over another relay than the peer's home. Only the home relay knows
// which process has a computer; another one may have a connection of the newer process alone. When the home is lost, this is
// the time until the servers have noticed and both processes are on the next one.
const sessionHeldElsewhere = 30 * time.Second

// peerFlows are this engine's open flows to one peer: how many, when one last received something, and when the peer's home relay
// last changed: its two processes do not get to the new one at the same moment.
type peerFlows struct {
	open         int
	heard, moved time.Time
}

// inUse reports whether an open flow to peer received something within SessionHeld: the process that has the peer's
// session lives, and nothing may move the session or its addresses to another one. After this engine's own relay connection was
// made anew it has as long to be heard again: a relay that restarted, or a network that was gone, took its connection too, and
// the other process may only have been back first.
func (s *Server) inUse(peer key.NodePublic) bool {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	flows := s.flows[peer]
	return flows != nil && !flows.heard.IsZero() && min(time.Since(flows.heard), time.Since(flows.moved), time.Since(s.relayConnected)) < SessionHeld
}

// fromElsewhere reports whether an answer over region says nothing about the process that has peer's session: a flow to peer is
// open, and region is not the peer's home relay (sessionHeldElsewhere).
func (s *Server) fromElsewhere(peer key.NodePublic, region tailcfg.DERPRegionID) bool {
	s.lb.mu.Lock()
	home := s.lb.contacts[peer].Home
	s.lb.mu.Unlock()
	if home == 0 || home == region {
		return false
	}
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	flows := s.flows[peer]
	return flows != nil && time.Since(flows.heard) < sessionHeldElsewhere
}

// homeMoved notes that peer has another home relay.
func (s *Server) homeMoved(peer key.NodePublic) {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if flows := s.flows[peer]; flows != nil {
		flows.moved = time.Now()
	}
}

// connected reports whether an open flow to peer has ever received something and the peer did not say it is leaving, however
// long it has been silent since: a flow that is dead is closed by its QUIC connection.
func (s *Server) connected(peer key.NodePublic) bool {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	flows := s.flows[peer]
	return flows != nil && !flows.heard.IsZero()
}

// strangerLocked reports whether start is another process than the one that has peer's session, while that one lives.
// peerReadyMu must be held.
func (s *Server) strangerLocked(peer key.NodePublic, start [meowNonceLen]byte) bool {
	prev, known := s.peerStarts[peer]
	return known && prev != start && s.inUse(peer)
}

// forgetHeard is for a peer that said it is leaving: what it sent last does not hold its session.
func (s *Server) forgetHeard(peer key.NodePublic) {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if flows := s.flows[peer]; flows != nil {
		flows.heard = time.Time{}
	}
}

// heardConn is an open flow to peer that notes when it receives.
type heardConn struct {
	ConnPacketConn
	server *Server
	peer   key.NodePublic
	once   sync.Once
}

func (s *Server) trackFlow(peer key.NodePublic, c ConnPacketConn) *heardConn {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if s.flows == nil {
		s.flows = make(map[key.NodePublic]*peerFlows)
	}
	if s.flows[peer] == nil {
		s.flows[peer] = &peerFlows{}
	}
	s.flows[peer].open++
	return &heardConn{ConnPacketConn: c, server: s, peer: peer}
}

func (c *heardConn) note(err error) {
	if err != nil {
		return
	}
	c.server.flowsMu.Lock()
	defer c.server.flowsMu.Unlock()
	if flows := c.server.flows[c.peer]; flows != nil {
		flows.heard = time.Now()
	}
}

func (c *heardConn) Read(b []byte) (int, error) {
	n, err := c.ConnPacketConn.Read(b)
	c.note(err)
	return n, err
}

func (c *heardConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, from, err := c.ConnPacketConn.ReadFrom(b)
	c.note(err)
	return n, from, err
}

func (c *heardConn) Close() error {
	c.once.Do(func() {
		c.server.flowsMu.Lock()
		defer c.server.flowsMu.Unlock()
		if flows := c.server.flows[c.peer]; flows.open > 1 {
			flows.open--
		} else {
			delete(c.server.flows, c.peer)
		}
	})
	return c.ConnPacketConn.Close()
}
